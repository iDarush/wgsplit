package main

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Config struct {
	ListenAddr      string
	BasicAuthUser   string
	BasicAuthPass   string
	WGInterface     string
	WGCommand       []string
	ClientConfigDir string
	DataFile        string
	SampleInterval  time.Duration
	Retention       time.Duration
	StaleAfter      time.Duration
	CompactInterval time.Duration
	Title           string
}

type PeerSample struct {
	PublicKey       string `json:"public_key"`
	Name            string `json:"name"`
	AllowedIP       string `json:"allowed_ip"`
	Endpoint        string `json:"endpoint"`
	LatestHandshake int64  `json:"latest_handshake"`
	RxBytes         uint64 `json:"rx_bytes"`
	TxBytes         uint64 `json:"tx_bytes"`
	Online          bool   `json:"online"`
}

type Sample struct {
	Timestamp int64        `json:"ts"`
	Peers     []PeerSample `json:"peers"`
}

type Store struct {
	mu      sync.RWMutex
	samples []Sample
	path    string
}

type ClientSummary struct {
	PublicKey           string  `json:"public_key"`
	PublicKeyShort      string  `json:"public_key_short"`
	Name                string  `json:"name"`
	AllowedIP           string  `json:"allowed_ip"`
	Endpoint            string  `json:"endpoint"`
	Online              bool    `json:"online"`
	LastHandshakeAgoSec int64   `json:"last_handshake_ago_sec"`
	DownloadBytes       uint64  `json:"download_bytes"`
	UploadBytes         uint64  `json:"upload_bytes"`
	DownloadBps         float64 `json:"download_bps"`
	UploadBps           float64 `json:"upload_bps"`
	CurrentDownBps      float64 `json:"current_down_bps"`
	CurrentUpBps        float64 `json:"current_up_bps"`
	UptimePercent       float64 `json:"uptime_percent"`
	Reconnects          int     `json:"reconnects"`
	LastSeenAt          int64   `json:"last_seen_at"`
	ObservedSeconds     int64   `json:"observed_seconds"`
}

type APIState struct {
	GeneratedAt      int64           `json:"generated_at"`
	SampledAt        int64           `json:"sampled_at"`
	Title            string          `json:"title"`
	Interface        string          `json:"interface"`
	Window           string          `json:"window"`
	SampleInterval   string          `json:"sample_interval"`
	StaleAfter       string          `json:"stale_after"`
	Windows          []WindowOption  `json:"windows"`
	LastError        string          `json:"last_error,omitempty"`
	TotalDownloadBps float64         `json:"total_download_bps"`
	TotalUploadBps   float64         `json:"total_upload_bps"`
	TotalDownload    uint64          `json:"total_download_bytes"`
	TotalUpload      uint64          `json:"total_upload_bytes"`
	OnlineClients    int             `json:"online_clients"`
	KnownClients     int             `json:"known_clients"`
	Clients          []ClientSummary `json:"clients"`
}

type peerPoint struct {
	ts   int64
	peer PeerSample
}

type WindowOption struct {
	Label   string `json:"label"`
	Seconds int64  `json:"seconds"`
}

var windows = []WindowOption{
	{Label: "5 минут", Seconds: int64((5 * time.Minute).Seconds())},
	{Label: "20 минут", Seconds: int64((20 * time.Minute).Seconds())},
	{Label: "час", Seconds: int64(time.Hour.Seconds())},
	{Label: "4 часа", Seconds: int64((4 * time.Hour).Seconds())},
	{Label: "сутки", Seconds: int64((24 * time.Hour).Seconds())},
	{Label: "2 суток", Seconds: int64((48 * time.Hour).Seconds())},
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatal(err)
	}
	if cfg.BasicAuthUser == "" || cfg.BasicAuthPass == "" || cfg.BasicAuthPass == "change-me" {
		log.Fatal("set BASIC_AUTH_USER and BASIC_AUTH_PASSWORD in the dashboard env file")
	}

	// Keep a boundary reading even when sampling shifts after a restart.
	store, err := openStore(cfg.DataFile, cfg.Retention+2*cfg.SampleInterval)
	if err != nil {
		log.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var lastErr atomicError
	go runSampler(ctx, cfg, store, &lastErr)
	go runCompactor(ctx, cfg, store)

	app := &App{cfg: cfg, store: store, lastErr: &lastErr}
	mux := http.NewServeMux()
	mux.HandleFunc("/", app.withAuth(app.index))
	mux.HandleFunc("/api/state", app.withAuth(app.apiState))

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("splitvpn dashboard listening on %s", cfg.ListenAddr)
	log.Fatal(srv.ListenAndServe())
}

type atomicError struct {
	mu  sync.RWMutex
	err string
}

func (a *atomicError) Set(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err == nil {
		a.err = ""
		return
	}
	a.err = err.Error()
}

func (a *atomicError) Get() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.err
}

func loadConfig() (Config, error) {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	for _, path := range candidateEnvFiles(env["WG_DASHBOARD_ENV"]) {
		if path == "" {
			continue
		}
		if _, err := os.Stat(path); err == nil {
			fileEnv, err := readEnvFile(path)
			if err != nil {
				return Config{}, err
			}
			for k, v := range fileEnv {
				if _, exists := env[k]; !exists {
					env[k] = v
				}
			}
			break
		}
	}

	cfg := Config{
		ListenAddr:      getEnv(env, "LISTEN_ADDR", ":8090"),
		BasicAuthUser:   env["BASIC_AUTH_USER"],
		BasicAuthPass:   env["BASIC_AUTH_PASSWORD"],
		WGInterface:     getEnv(env, "WG_INTERFACE", "wg1"),
		WGCommand:       strings.Fields(getEnv(env, "WG_COMMAND", "wg")),
		ClientConfigDir: getEnv(env, "CLIENT_CONFIG_DIR", "/etc/wireguard/clients"),
		DataFile:        getEnv(env, "DATA_FILE", "/var/lib/splitvpn-dashboard/samples.jsonl"),
		Title:           getEnv(env, "TITLE", "SplitVPN RU"),
	}
	var err error
	cfg.SampleInterval, err = parseDuration(getEnv(env, "SAMPLE_INTERVAL", "10s"))
	if err != nil {
		return Config{}, fmt.Errorf("SAMPLE_INTERVAL: %w", err)
	}
	cfg.Retention, err = parseDuration(getEnv(env, "RETENTION", "48h"))
	if err != nil {
		return Config{}, fmt.Errorf("RETENTION: %w", err)
	}
	cfg.StaleAfter, err = parseDuration(getEnv(env, "STALE_AFTER", "3m"))
	if err != nil {
		return Config{}, fmt.Errorf("STALE_AFTER: %w", err)
	}
	cfg.CompactInterval, err = parseDuration(getEnv(env, "COMPACT_INTERVAL", "10m"))
	if err != nil {
		return Config{}, fmt.Errorf("COMPACT_INTERVAL: %w", err)
	}
	if len(cfg.WGCommand) == 0 {
		return Config{}, errors.New("WG_COMMAND is empty")
	}
	if cfg.SampleInterval < time.Second {
		return Config{}, errors.New("SAMPLE_INTERVAL must be at least 1s")
	}
	if cfg.Retention < time.Hour {
		return Config{}, errors.New("RETENTION must be at least 1h")
	}
	return cfg, nil
}

func candidateEnvFiles(explicit string) []string {
	return []string{explicit, ".env", "/etc/splitvpn/wg-dashboard.env"}
}

func readEnvFile(path string) (map[string]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	out := map[string]string{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		out[k] = v
	}
	return out, scanner.Err()
}

func getEnv(env map[string]string, key string, fallback string) string {
	if v := strings.TrimSpace(env[key]); v != "" {
		return v
	}
	return fallback
}

func parseDuration(v string) (time.Duration, error) {
	if _, err := strconv.Atoi(v); err == nil {
		v += "s"
	}
	return time.ParseDuration(v)
}

func openStore(path string, retention time.Duration) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	store := &Store{path: path}
	cutoff := time.Now().Add(-retention).Unix()

	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	buf := make([]byte, 0, 1024*1024)
	scanner.Buffer(buf, 16*1024*1024)
	for scanner.Scan() {
		var sample Sample
		if err := json.Unmarshal(scanner.Bytes(), &sample); err != nil {
			log.Printf("skip malformed sample: %v", err)
			continue
		}
		if sample.Timestamp >= cutoff {
			store.samples = append(store.samples, sample)
		}
	}
	return store, scanner.Err()
}

func (s *Store) Append(sample Sample) error {
	line, err := json.Marshal(sample)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	file, err := os.OpenFile(s.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	if _, err := file.Write(append(line, '\n')); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	s.samples = append(s.samples, sample)
	return nil
}

func (s *Store) SnapshotWindow(seconds int64) []Sample {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.samples) == 0 {
		return nil
	}
	// Anchor both ends to measurements, independent of the UI polling time.
	cutoff := s.samples[len(s.samples)-1].Timestamp - seconds
	idx := sort.Search(len(s.samples), func(i int) bool {
		return s.samples[i].Timestamp >= cutoff
	})
	if idx > 0 && s.samples[idx].Timestamp > cutoff {
		idx-- // Only used to estimate traffic at the left boundary.
	}
	out := make([]Sample, len(s.samples[idx:]))
	copy(out, s.samples[idx:])
	return out
}

func (s *Store) Compact(retention time.Duration) error {
	cutoff := time.Now().Add(-retention).Unix()

	s.mu.Lock()
	defer s.mu.Unlock()

	idx := sort.Search(len(s.samples), func(i int) bool {
		return s.samples[i].Timestamp >= cutoff
	})
	s.samples = append([]Sample(nil), s.samples[idx:]...)

	tmp := s.path + ".tmp"
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(file)
	for _, sample := range s.samples {
		if err := enc.Encode(sample); err != nil {
			_ = file.Close()
			return err
		}
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func runSampler(ctx context.Context, cfg Config, store *Store, lastErr *atomicError) {
	ticker := time.NewTicker(cfg.SampleInterval)
	defer ticker.Stop()

	for {
		sample, err := collectSample(ctx, cfg)
		if err != nil {
			lastErr.Set(err)
			log.Printf("sample failed: %v", err)
		} else {
			lastErr.Set(nil)
			if err := store.Append(sample); err != nil {
				lastErr.Set(err)
				log.Printf("store sample failed: %v", err)
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func runCompactor(ctx context.Context, cfg Config, store *Store) {
	ticker := time.NewTicker(cfg.CompactInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := store.Compact(cfg.Retention + 2*cfg.SampleInterval); err != nil {
				log.Printf("compact failed: %v", err)
			}
		}
	}
}

func collectSample(ctx context.Context, cfg Config) (Sample, error) {
	now := time.Now()
	nameByIP := loadClientNames(cfg.ClientConfigDir)

	args := append([]string{}, cfg.WGCommand[1:]...)
	args = append(args, "show", cfg.WGInterface, "dump")
	cmdCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, cfg.WGCommand[0], args...)
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return Sample{}, fmt.Errorf("wg dump failed: %v: %s", err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return Sample{}, fmt.Errorf("wg dump failed: %w", err)
	}

	peers, err := parseWGDump(string(out), nameByIP, now, cfg.StaleAfter)
	if err != nil {
		return Sample{}, err
	}
	return Sample{Timestamp: now.Unix(), Peers: peers}, nil
}

func loadClientNames(dir string) map[string]string {
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".conf") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		addr := firstConfigValue(path, "Address")
		if addr == "" {
			continue
		}
		ip := strings.TrimSpace(strings.Split(addr, ",")[0])
		ip = strings.TrimSpace(strings.Split(ip, "/")[0])
		if ip == "" {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), ".conf")
		out[ip] = name
	}
	return out
}

func firstConfigValue(path string, key string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	prefix := strings.ToLower(key)
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "[") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(k), prefix) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func parseWGDump(raw string, nameByIP map[string]string, now time.Time, staleAfter time.Duration) ([]PeerSample, error) {
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
		return nil, errors.New("empty wg dump")
	}

	var peers []PeerSample
	for _, line := range lines[1:] {
		fields := strings.Split(line, "\t")
		if len(fields) < 8 {
			return nil, fmt.Errorf("unexpected wg dump line with %d fields", len(fields))
		}
		allowed := firstAllowedIP(fields[3])
		allowedHost := strings.TrimSpace(strings.Split(allowed, "/")[0])
		latestHandshake, _ := strconv.ParseInt(fields[4], 10, 64)
		rx, _ := strconv.ParseUint(fields[5], 10, 64)
		tx, _ := strconv.ParseUint(fields[6], 10, 64)
		name := nameByIP[allowedHost]
		if name == "" {
			name = allowedHost
		}
		online := latestHandshake > 0 && now.Sub(time.Unix(latestHandshake, 0)) <= staleAfter
		peers = append(peers, PeerSample{
			PublicKey:       fields[0],
			Name:            name,
			AllowedIP:       allowed,
			Endpoint:        emptyNone(fields[2]),
			LatestHandshake: latestHandshake,
			RxBytes:         rx,
			TxBytes:         tx,
			Online:          online,
		})
	}
	sort.Slice(peers, func(i, j int) bool {
		return peers[i].AllowedIP < peers[j].AllowedIP
	})
	return peers, nil
}

func firstAllowedIP(v string) string {
	if v == "" || v == "(none)" {
		return ""
	}
	return strings.TrimSpace(strings.Split(v, ",")[0])
}

func emptyNone(v string) string {
	if v == "(none)" {
		return ""
	}
	return v
}

type App struct {
	cfg     Config
	store   *Store
	lastErr *atomicError
}

func (a *App) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		userOK := subtle.ConstantTimeCompare([]byte(user), []byte(a.cfg.BasicAuthUser)) == 1
		passOK := subtle.ConstantTimeCompare([]byte(pass), []byte(a.cfg.BasicAuthPass)) == 1
		if !ok || !userOK || !passOK {
			w.Header().Set("WWW-Authenticate", `Basic realm="splitvpn-dashboard"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func (a *App) index(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := indexTemplate.Execute(w, map[string]any{"Title": a.cfg.Title}); err != nil {
		log.Printf("render index failed: %v", err)
	}
}

func (a *App) apiState(w http.ResponseWriter, r *http.Request) {
	window := chooseWindow(r.URL.Query().Get("window"))
	state := a.buildState(window)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(state)
}

func chooseWindow(raw string) WindowOption {
	for _, opt := range windows {
		if raw == strconv.FormatInt(opt.Seconds, 10) || raw == opt.Label {
			return opt
		}
	}
	return windows[0]
}

func (a *App) buildState(window WindowOption) APIState {
	now := time.Now()
	samples := a.store.SnapshotWindow(window.Seconds)
	if len(samples) > 0 && samples[len(samples)-1].Timestamp < now.Unix()-window.Seconds {
		samples = nil
	}
	clients := summarizeClients(samples, now, time.Duration(window.Seconds)*time.Second)

	state := APIState{
		GeneratedAt:    now.Unix(),
		Title:          a.cfg.Title,
		Interface:      a.cfg.WGInterface,
		Window:         window.Label,
		SampleInterval: a.cfg.SampleInterval.String(),
		StaleAfter:     a.cfg.StaleAfter.String(),
		Windows:        windows,
		LastError:      a.lastErr.Get(),
		KnownClients:   len(clients),
		Clients:        clients,
	}
	if len(samples) > 0 {
		state.SampledAt = samples[len(samples)-1].Timestamp
	}
	for _, c := range clients {
		state.TotalDownload += c.DownloadBytes
		state.TotalUpload += c.UploadBytes
		state.TotalDownloadBps += c.CurrentDownBps
		state.TotalUploadBps += c.CurrentUpBps
		if c.Online {
			state.OnlineClients++
		}
	}
	return state
}

func summarizeClients(samples []Sample, now time.Time, window time.Duration) []ClientSummary {
	if len(samples) == 0 {
		return nil
	}
	cutoff := samples[len(samples)-1].Timestamp - int64(window/time.Second)
	before := make(map[string]peerPoint)
	if samples[0].Timestamp < cutoff {
		for _, peer := range samples[0].Peers {
			before[peer.PublicKey] = peerPoint{ts: samples[0].Timestamp, peer: peer}
		}
		samples = samples[1:]
	}
	byKey := map[string][]peerPoint{}
	var latestSampleAt int64
	for _, sample := range samples {
		if sample.Timestamp > latestSampleAt {
			latestSampleAt = sample.Timestamp
		}
		for _, peer := range sample.Peers {
			if peer.PublicKey == "" {
				continue
			}
			byKey[peer.PublicKey] = append(byKey[peer.PublicKey], peerPoint{ts: sample.Timestamp, peer: peer})
		}
	}

	var clients []ClientSummary
	for publicKey, points := range byKey {
		sort.Slice(points, func(i, j int) bool { return points[i].ts < points[j].ts })
		if len(points) == 0 {
			continue
		}
		first := points[0]
		last := points[len(points)-1]

		var upDelta, downDelta uint64
		start := first.ts
		if prev, ok := before[publicKey]; ok && first.ts == samples[0].Timestamp && first.ts > cutoff {
			// Prorate only the overlapping part. The extra reading must not
			// affect online status, uptime, reconnects or current rates.
			fraction := float64(first.ts-cutoff) / float64(first.ts-prev.ts)
			if first.peer.RxBytes >= prev.peer.RxBytes {
				upDelta = uint64(float64(first.peer.RxBytes-prev.peer.RxBytes)*fraction + 0.5)
			}
			if first.peer.TxBytes >= prev.peer.TxBytes {
				downDelta = uint64(float64(first.peer.TxBytes-prev.peer.TxBytes)*fraction + 0.5)
			}
			start = cutoff
		}
		var onlineCount int
		var reconnects int
		var prevOnline bool
		var prevEndpoint string
		var havePrev bool

		for i, p := range points {
			if p.peer.Online {
				onlineCount++
			}
			if havePrev {
				prev := points[i-1]
				if p.peer.Online && !prevOnline {
					reconnects++
				}
				if p.peer.Online && prevEndpoint != "" && p.peer.Endpoint != "" && p.peer.Endpoint != prevEndpoint {
					reconnects++
				}
				if p.peer.RxBytes >= prev.peer.RxBytes {
					upDelta += p.peer.RxBytes - prev.peer.RxBytes
				}
				if p.peer.TxBytes >= prev.peer.TxBytes {
					downDelta += p.peer.TxBytes - prev.peer.TxBytes
				}
			}
			prevOnline = p.peer.Online
			prevEndpoint = p.peer.Endpoint
			havePrev = true
		}

		elapsed := float64(last.ts - start)
		if elapsed <= 0 {
			elapsed = window.Seconds()
		}
		currentUp, currentDown := currentRates(points)
		online := last.peer.Online
		// A removed peer remains in history, but has no current activity.
		if last.ts < latestSampleAt {
			online = false
			currentUp, currentDown = 0, 0
		}
		lastHandshakeAgo := int64(0)
		if last.peer.LatestHandshake > 0 {
			lastHandshakeAgo = int64(now.Sub(time.Unix(last.peer.LatestHandshake, 0)).Seconds())
		} else {
			lastHandshakeAgo = -1
		}
		clients = append(clients, ClientSummary{
			PublicKey:           publicKey,
			PublicKeyShort:      shortKey(publicKey),
			Name:                last.peer.Name,
			AllowedIP:           last.peer.AllowedIP,
			Endpoint:            last.peer.Endpoint,
			Online:              online,
			LastHandshakeAgoSec: lastHandshakeAgo,
			DownloadBytes:       downDelta,
			UploadBytes:         upDelta,
			ObservedSeconds:     last.ts - start,
			DownloadBps:         float64(downDelta) * 8 / elapsed,
			UploadBps:           float64(upDelta) * 8 / elapsed,
			CurrentDownBps:      currentDown,
			CurrentUpBps:        currentUp,
			UptimePercent:       100 * float64(onlineCount) / float64(len(points)),
			Reconnects:          reconnects,
			LastSeenAt:          last.ts,
		})
	}

	sort.Slice(clients, func(i, j int) bool {
		totalI := clients[i].DownloadBps + clients[i].UploadBps
		totalJ := clients[j].DownloadBps + clients[j].UploadBps
		if totalI == totalJ {
			return clients[i].Name < clients[j].Name
		}
		return totalI > totalJ
	})
	return clients
}

func currentRates(points []peerPoint) (float64, float64) {
	for i := len(points) - 1; i > 0; i-- {
		prev := points[i-1]
		last := points[i]
		elapsed := float64(last.ts - prev.ts)
		if elapsed <= 0 {
			continue
		}
		var upDelta uint64
		var downDelta uint64
		if last.peer.RxBytes >= prev.peer.RxBytes {
			upDelta = last.peer.RxBytes - prev.peer.RxBytes
		}
		if last.peer.TxBytes >= prev.peer.TxBytes {
			downDelta = last.peer.TxBytes - prev.peer.TxBytes
		}
		return float64(upDelta) * 8 / elapsed, float64(downDelta) * 8 / elapsed
	}
	return 0, 0
}

func shortKey(key string) string {
	if len(key) <= 12 {
		return key
	}
	return key[:6] + "..." + key[len(key)-6:]
}

var indexTemplate = template.Must(template.New("index").Parse(`<!doctype html>
<html lang="ru">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>{{ .Title }}</title>
  <style>
    :root {
      color-scheme: light;
      --bg: #f4f6f8;
      --panel: #ffffff;
      --panel-2: #eef2f5;
      --text: #17202a;
      --muted: #667481;
      --line: #d8e0e7;
      --good: #168255;
      --warn: #b56a13;
      --bad: #b3333a;
      --accent: #256fbd;
      --accent-soft: #e6f0fb;
      --shadow: 0 12px 30px rgba(31, 42, 55, .08);
    }
    * { box-sizing: border-box; }
    html { scrollbar-gutter: stable; }
    body {
      margin: 0;
      min-height: 100vh;
      background: var(--bg);
      color: var(--text);
      font: 14px/1.45 Inter, ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
    }
    header {
      border-bottom: 1px solid var(--line);
      background: rgba(255,255,255,.86);
      backdrop-filter: blur(10px);
      position: sticky;
      top: 0;
      z-index: 2;
    }
	.wrap { width: min(1350px, calc(100% - 32px)); margin: 0 auto; }
    .topbar {
      min-height: 70px;
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 20px;
    }
    h1 { margin: 0; font-size: 22px; font-weight: 720; letter-spacing: 0; }
    .sub { color: var(--muted); font-size: 13px; margin-top: 2px; }
    .tabs { display: flex; gap: 6px; flex-wrap: wrap; justify-content: flex-end; }
    .tabs button {
      border: 1px solid var(--line);
      background: #fff;
      color: var(--text);
      border-radius: 7px;
      padding: 8px 10px;
      cursor: pointer;
      min-width: 76px;
    }
    .tabs button.active {
      color: #fff;
      background: var(--accent);
      border-color: var(--accent);
    }
    main { padding: 22px 0 34px; }
    .status {
      display: grid;
      grid-template-columns: repeat(4, minmax(0, 1fr));
      gap: 12px;
      margin-bottom: 16px;
    }
    .metric, .panel {
      background: var(--panel);
      border: 1px solid var(--line);
      border-radius: 8px;
      box-shadow: var(--shadow);
    }
    .metric { padding: 16px; min-height: 94px; }
    .label { color: var(--muted); font-size: 12px; text-transform: uppercase; letter-spacing: .04em; }
    .value { font-size: 26px; font-weight: 760; margin-top: 7px; letter-spacing: 0; }
    .hint { color: var(--muted); margin-top: 4px; }
    .panel { overflow: hidden; }
    .panel-head {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 12px;
      padding: 14px 16px;
      border-bottom: 1px solid var(--line);
      background: #fbfcfd;
    }
    .panel-title { font-size: 16px; font-weight: 720; }
    .error {
      display: none;
      color: #fff;
      background: var(--bad);
      padding: 10px 12px;
      border-radius: 7px;
      margin-bottom: 14px;
    }
    .table-wrap { overflow-x: auto; }
    table {
      width: 100%;
      min-width: 1100px;
      table-layout: fixed;
      border-collapse: collapse;
      font-variant-numeric: tabular-nums;
    }
    col.rate { width: 146px; }
    col.with-bar { width: 246px; }
    col.traffic { width: 174px; }
    col.uptime { width: 92px; }
    col.reconnects { width: 122px; }
    col.handshake { width: 120px; }
    th, td { padding: 11px 14px; border-bottom: 1px solid var(--line); text-align: left; white-space: nowrap; }
    th {
      color: var(--muted);
      font-size: 12px;
      font-weight: 680;
      background: var(--panel-2);
      text-transform: uppercase;
      letter-spacing: .04em;
    }
    td.num, th.num { text-align: right; }
    th button {
      padding: 0;
      border: 0;
      background: none;
      color: inherit;
      font: inherit;
      text-transform: inherit;
      letter-spacing: inherit;
      cursor: pointer;
    }
    th button::after { content: "↕"; display: inline-block; width: 16px; }
    th[aria-sort], th button:hover { color: var(--accent); }
    th[aria-sort="ascending"] button::after { content: "▲"; }
    th[aria-sort="descending"] button::after { content: "▼"; }
    tr:last-child td { border-bottom: 0; }
    .client { display: flex; align-items: center; gap: 9px; white-space: normal; overflow-wrap: anywhere; }
    .client > div { min-width: 0; }
    .dot { width: 9px; height: 9px; border-radius: 50%; background: var(--bad); flex: 0 0 auto; }
    .dot.on { background: var(--good); box-shadow: 0 0 0 4px rgba(22,130,85,.12); }
    .name { font-weight: 720; }
    .addr, .mono { color: var(--muted); font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 12px; }
    .average { position: relative; }
    .bar {
      position: absolute;
      left: 14px;
      top: 50%;
      transform: translateY(-50%);
      height: 7px;
      width: 100px;
      background: #e3e9ee;
      border-radius: 999px;
      overflow: hidden;
    }
    .bar span { display: block; height: 100%; background: var(--accent); width: 0; }
    .pill {
      display: inline-flex;
      align-items: center;
      min-height: 24px;
      padding: 3px 8px;
      border-radius: 999px;
      background: var(--accent-soft);
      color: #174f88;
      font-weight: 680;
    }
    @media (max-width: 820px) {
      .topbar { align-items: flex-start; flex-direction: column; padding: 14px 0; }
      .tabs { justify-content: flex-start; }
      .status { grid-template-columns: repeat(2, minmax(0, 1fr)); }
    }
    @media (max-width: 520px) {
	  .wrap { width: min(100% - 20px, 1350px); }
      .status { grid-template-columns: 1fr; }
      .value { font-size: 23px; }
      .tabs button { min-width: auto; }
    }
  </style>
</head>
<body>
  <header>
    <div class="wrap topbar">
      <div>
        <h1 id="title">{{ .Title }}</h1>
        <div class="sub" id="meta">загрузка...</div>
      </div>
      <div class="tabs" id="tabs"></div>
    </div>
  </header>
  <main class="wrap">
    <div class="error" id="error"></div>
    <section class="status">
      <div class="metric">
        <div class="label">Клиенты онлайн</div>
        <div class="value" id="online">-</div>
        <div class="hint" id="known">-</div>
      </div>
      <div class="metric">
        <div class="label">Сейчас к клиентам</div>
        <div class="value" id="downRate">-</div>
        <div class="hint" id="downTotal">-</div>
      </div>
      <div class="metric">
        <div class="label">Сейчас от клиентов</div>
        <div class="value" id="upRate">-</div>
        <div class="hint" id="upTotal">-</div>
      </div>
      <div class="metric">
        <div class="label">Окно</div>
        <div class="value" id="windowName">-</div>
        <div class="hint" id="sampleInfo">-</div>
      </div>
    </section>
    <section class="panel">
      <div class="panel-head">
        <div class="panel-title">Клиенты WireGuard</div>
        <div class="hint" id="updated">-</div>
      </div>
      <div class="table-wrap">
        <table>
          <colgroup>
            <col>
            <col class="rate">
            <col class="with-bar">
            <col class="traffic">
            <col class="uptime">
            <col class="reconnects">
            <col class="handshake">
          </colgroup>
          <thead>
            <tr>
              <th>Клиент</th>
              <th class="num"><button data-sort="current" title="Сортировать по сумме ↓ и ↑">Сейчас</button></th>
              <th class="num" aria-sort="descending"><button data-sort="average" title="Сортировать по сумме ↓ и ↑">Средняя</button></th>
              <th class="num"><button data-sort="traffic" title="Сортировать по сумме ↓ и ↑">Трафик за окно</button></th>
              <th class="num">Аптайм</th>
              <th class="num">Переподкл.</th>
              <th>Handshake</th>
            </tr>
          </thead>
          <tbody id="clients"></tbody>
        </table>
      </div>
    </section>
  </main>
  <script>
    let currentWindow = localStorage.getItem("wg-window") || "300";

    function fmtBits(bps) {
      if (!isFinite(bps) || bps <= 0) return "0 bit/s";
      const units = ["bit/s", "Kbit/s", "Mbit/s", "Gbit/s"];
      let n = bps, i = 0;
      while (n >= 1000 && i < units.length - 1) { n /= 1000; i++; }
      return (n >= 10 || i === 0 ? n.toFixed(0) : n.toFixed(1)) + " " + units[i];
    }
    function fmtBytes(bytes) {
      if (!bytes) return "0 B";
      const units = ["B", "KiB", "MiB", "GiB", "TiB"];
      let n = bytes, i = 0;
      while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
      return (n >= 10 || i === 0 ? n.toFixed(0) : n.toFixed(1)) + " " + units[i];
    }
    function fmtAgo(sec) {
      if (sec < 0) return "never";
      if (sec < 60) return sec + "s ago";
      if (sec < 3600) return Math.floor(sec / 60) + "m ago";
      if (sec < 86400) return Math.floor(sec / 3600) + "h ago";
      return Math.floor(sec / 86400) + "d ago";
    }
    function text(id, value) { document.getElementById(id).textContent = value; }

    function renderTabs(windows) {
      const root = document.getElementById("tabs");
      root.innerHTML = "";
      for (const w of windows) {
        const btn = document.createElement("button");
        btn.textContent = w.label;
        btn.className = String(w.seconds) === String(currentWindow) ? "active" : "";
        btn.onclick = () => {
          currentWindow = String(w.seconds);
          localStorage.setItem("wg-window", currentWindow);
          load();
        };
        root.appendChild(btn);
      }
    }

    const totals = {
      current: c => c.current_down_bps + c.current_up_bps,
      average: c => c.download_bps + c.upload_bps,
      traffic: c => c.download_bytes + c.upload_bytes
    };
    let sortBy = "average", descending = true, latestClients = [];
    for (const button of document.querySelectorAll("button[data-sort]")) {
      button.onclick = () => {
        descending = sortBy !== button.dataset.sort || !descending;
        sortBy = button.dataset.sort;
        document.querySelector("th[aria-sort]").removeAttribute("aria-sort");
        button.parentElement.setAttribute("aria-sort", descending ? "descending" : "ascending");
        renderClients(latestClients);
      };
    }

    function renderClients(clients) {
      latestClients = clients;
      const total = totals[sortBy];
      const sorted = clients.slice().sort((a, b) =>
        (descending ? total(b) - total(a) : total(a) - total(b)) || a.name.localeCompare(b.name));
      const maxRate = Math.max(...clients.map(c => c.download_bps + c.upload_bps)) || 1;
      const body = document.getElementById("clients");
      body.innerHTML = "";
      for (const c of sorted) {
        const tr = document.createElement("tr");
        const share = 100 * (c.download_bps + c.upload_bps) / maxRate;
        tr.innerHTML =
          '<td><div class="client"><span class="dot ' + (c.online ? "on" : "") + '"></span><div>' +
          '<div class="name"></div><div class="mono"></div><div class="addr"></div></div></div></td>' +
          '<td class="num">↓ ' + fmtBits(c.current_down_bps) + '<br>↑ ' + fmtBits(c.current_up_bps) + '</td>' +
          '<td class="num average"><span class="bar" title="Средняя ↓ + ↑ относительно лидера за окно"><span style="width:' + share + '%"></span></span>↓ ' + fmtBits(c.download_bps) + '<br>↑ ' + fmtBits(c.upload_bps) + '</td>' +
          '<td class="num">↓ ' + fmtBytes(c.download_bytes) + '<br>↑ ' + fmtBytes(c.upload_bytes) + '</td>' +
          '<td class="num"><span class="pill">' + c.uptime_percent.toFixed(0) + '%</span></td>' +
          '<td class="num">' + c.reconnects + '</td>' +
          '<td>' + fmtAgo(c.last_handshake_ago_sec) + '</td>';
        tr.querySelector(".name").textContent = c.name || c.public_key_short;
        tr.querySelector(".addr").textContent = (c.allowed_ip || "-") + " / " + c.public_key_short;
        tr.querySelector(".mono").textContent = c.endpoint || "-";
        tr.querySelector(".average").title = "Период наблюдения: " + c.observed_seconds + " с";
        body.appendChild(tr);
      }
      if (clients.length === 0) {
        const tr = document.createElement("tr");
        tr.innerHTML = '<td colspan="7" class="hint">Нет данных за выбранное окно</td>';
        body.appendChild(tr);
      }
    }

    let requestId = 0;
    async function load() {
      const id = ++requestId;
      const res = await fetch("/api/state?window=" + encodeURIComponent(currentWindow), {cache: "no-store"});
      if (!res.ok) throw new Error("HTTP " + res.status);
      const data = await res.json();
      if (id !== requestId) return;
      renderTabs(data.windows || []);
      text("title", data.title);
      text("meta", data.interface + " / " + data.known_clients + " known / stale after " + data.stale_after);
      text("online", data.online_clients + "/" + data.known_clients);
      text("known", "активные peer за выбранное окно");
      text("downRate", fmtBits(data.total_download_bps));
      text("downTotal", fmtBytes(data.total_download_bytes) + " за окно");
      text("upRate", fmtBits(data.total_upload_bps));
      text("upTotal", fmtBytes(data.total_upload_bytes) + " за окно");
      text("windowName", data.window);
      text("sampleInfo", "sample " + data.sample_interval);
      text("updated", data.sampled_at ? new Date(data.sampled_at * 1000).toLocaleTimeString() : "—");
      const err = document.getElementById("error");
      if (data.last_error) {
        err.style.display = "block";
        err.textContent = data.last_error;
      } else {
        err.style.display = "none";
      }
      renderClients(data.clients || []);
    }

    async function loop() {
      try { await load(); }
      catch (err) {
        const box = document.getElementById("error");
        box.style.display = "block";
        box.textContent = err.message;
      }
      setTimeout(loop, 5000);
    }
    loop();
  </script>
</body>
</html>`))

package main

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"time"
)

const schema = `
CREATE TABLE IF NOT EXISTS recent(ts INTEGER,src TEXT,data TEXT NOT NULL,PRIMARY KEY(ts,src));
CREATE TABLE IF NOT EXISTS meta(k TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS samples(ts INTEGER PRIMARY KEY,data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS keys(id INTEGER PRIMARY KEY,name TEXT UNIQUE);
CREATE TABLE IF NOT EXISTS metrics(id INTEGER,ts INTEGER,step INTEGER,v REAL,hi REAL,n INTEGER,PRIMARY KEY(id,ts,step)) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS roll ON metrics(step,ts);
CREATE TABLE IF NOT EXISTS events(id INTEGER PRIMARY KEY,ts INTEGER,until INTEGER,kind TEXT,level INTEGER,peak REAL,details TEXT);
CREATE INDEX IF NOT EXISTS evt ON events(ts);
`

func openStore(path string, retention time.Duration) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		return nil, err
	}
	name := path + ".sqlite"
	f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	f.Close()
	db, err := sql.Open("sqlite", name+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	s := &Store{db: db}
	if err = s.load(path, time.Now().Add(-retention).Unix()); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}
func (s *Store) load(path string, since int64) error {
	if _, err := s.db.Exec(schema); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := tx.Exec("INSERT OR IGNORE INTO meta VALUES('jsonl-import')")
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 1 {
		f, e := os.Open(path)
		if e == nil {
			defer f.Close()
			scan := bufio.NewScanner(f)
			scan.Buffer(make([]byte, 65536), 16<<20)
			stmt, e := tx.Prepare("INSERT OR REPLACE INTO samples VALUES(?,?)")
			if e != nil {
				return e
			}
			defer stmt.Close()
			count := 0
			for scan.Scan() {
				var stamp struct {
					TS int64 `json:"ts"`
				}
				if e = json.Unmarshal(scan.Bytes(), &stamp); e != nil || stamp.TS <= 0 {
					return fmt.Errorf("invalid history at line %d", count+1)
				}
				if _, e = stmt.Exec(stamp.TS, scan.Bytes()); e != nil {
					return e
				}
				count++
			}
			if e = scan.Err(); e != nil {
				return e
			}
			log.Printf("imported %d JSONL samples", count)
		} else if !errors.Is(e, os.ErrNotExist) {
			return e
		}
	}
	rows, err := tx.Query("SELECT data FROM samples WHERE ts>=? ORDER BY ts", since)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		var v Sample
		if err = rows.Scan(&data); err != nil {
			return err
		}
		if err = json.Unmarshal(data, &v); err != nil {
			return err
		}
		s.samples = append(s.samples, v)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) Append(v Sample) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, e = s.db.Exec("insert or replace into samples values(?,?)", v.Timestamp, b); e != nil {
		return e
	}
	if n := len(s.samples); n > 0 && s.samples[n-1].Timestamp == v.Timestamp {
		s.samples[n-1] = v
	} else {
		s.samples = append(s.samples, v)
	}
	return nil
}

// Batch index writes so one second of telemetry does not dirty hundreds of pages.
func (s *Store) flush() error {
	tx, e := s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	for _, q := range []string{
		"INSERT OR IGNORE INTO keys(name) SELECT DISTINCT j.key FROM recent,json_each(recent.data) j",
		"INSERT OR REPLACE INTO metrics SELECT keys.id,ts,1,j.value,j.value,1 FROM recent,json_each(recent.data) j JOIN keys ON keys.name=j.key",
		"DELETE FROM recent",
	} {
		if _, e = tx.Exec(q); e != nil {
			return e
		}
	}
	return tx.Commit()
}
func (s *Store) rollup(now int64) error {
	if e := s.flush(); e != nil {
		return e
	}
	for _, r := range [][3]int64{{1, 10, 2}, {10, 60, 14}, {60, 0, 90}} {
		step, next, days := r[0], r[1], r[2]
		cutoff := (now - days*86400) / 60 * 60
		// Limit each transaction even when the dashboard was offline for days.
		for {
			var earliest sql.NullInt64
			if e := s.db.QueryRow("select min(ts) from metrics where step=? and ts<?", step, cutoff).Scan(&earliest); e != nil {
				return e
			}
			if !earliest.Valid {
				break
			}
			end := min(cutoff, earliest.Int64/60*60+600*step)
			tx, e := s.db.Begin()
			if e != nil {
				return e
			}
			if next > 0 {
				_, e = tx.Exec("insert or replace into metrics select id,ts/?*?, ?,sum(v),max(hi),sum(n) from metrics where step=? and ts<? group by id,ts/?", next, next, next, step, end, next)
			}
			if e == nil {
				_, e = tx.Exec("delete from metrics where step=? and ts<?", step, end)
			}
			if e != nil {
				tx.Rollback()
				return e
			}
			if e = tx.Commit(); e != nil {
				return e
			}
		}
	}
	_, e := s.db.Exec("delete from events where until<?", now-180*86400)
	return e
}

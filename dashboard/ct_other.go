//go:build !linux

package main

import "errors"

func connections(map[string]*PeerInfo) error { return errors.New("Linux only") }

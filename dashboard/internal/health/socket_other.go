//go:build !linux

package health

import (
	"errors"
	"syscall"
)

type Traffic struct{}

func Bind(syscall.Conn, string) error               { return errors.New("Linux required") }
func (*Traffic) Watch(string, string, bool)         {}
func (*Traffic) Game() Values                       { return Values{} }
func (*Traffic) Take() map[string]map[string]uint64 { return nil }

package main

import (
	"errors"
	"net"
	"strings"
	"testing"
)

type testListener struct{ closed bool }

func (l *testListener) Accept() (net.Conn, error) { return nil, errors.New("not used") }
func (l *testListener) Close() error              { l.closed = true; return nil }
func (l *testListener) Addr() net.Addr            { return testAddr("portal") }

type testAddr string

func (a testAddr) Network() string { return string(a) }
func (a testAddr) String() string  { return string(a) }

func TestOpenPortalFirst_ReservesPortalBeforeStartingFiles(t *testing.T) {
	var order []string
	want := &testListener{}
	ln, err := openPortalFirst(func() (net.Listener, error) {
		order = append(order, "portal")
		return want, nil
	}, func(portal net.Listener) error {
		order = append(order, "files")
		if portal != want || want.closed {
			t.Fatal("the portal listener was not held open while files started")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if ln != want || strings.Join(order, ",") != "portal,files" {
		t.Fatalf("listener %v, order %v", ln, order)
	}
}

package main

import (
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestSignatures(t *testing.T) {
	props := []unitProperty{prop("ExecStart", []execCommand{{Path: "/x", Argv: []string{"/x"}}})}
	aux := []struct {
		Name  string
		Props []unitProperty
	}{}
	if got := dbus.SignatureOf("", "", props, aux).String(); got != "ssa(sv)a(sa(sv))" {
		t.Fatalf("StartTransientUnit signature = %s", got)
	}
	if got := props[0].Value.Signature().String(); got != "a(sasb)" {
		t.Fatalf("ExecStart signature = %s", got)
	}
	if got := dbus.MakeVariant(dbus.UnixFD(1)).Signature().String(); got != "h" {
		t.Fatalf("fd signature = %s", got)
	}
}

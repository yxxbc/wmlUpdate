package main

import "testing"

func TestValidateListenAddr(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:0", "127.0.0.1:8080", "[::1]:0", "localhost:0"} {
		if err := validateListenAddr(addr); err != nil {
			t.Fatalf("validateListenAddr(%q) = %v, want nil", addr, err)
		}
	}
	for _, addr := range []string{"0.0.0.0:0", ":8080", "192.168.1.5:9000", "example.com:80", "not-an-address"} {
		if err := validateListenAddr(addr); err == nil {
			t.Fatalf("validateListenAddr(%q) = nil, want error", addr)
		}
	}
}

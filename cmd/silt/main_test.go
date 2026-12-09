package main

import (
	"testing"
	"time"
)

func TestDebounce(t *testing.T) {
	allow := debounce(time.Hour)
	if !allow() {
		t.Fatal("first call should run")
	}
	if allow() {
		t.Fatal("a call within the interval should be skipped")
	}

	always := debounce(0)
	for i := range 3 {
		if !always() {
			t.Fatalf("call %d with a zero interval should run", i)
		}
	}
}

package testenv

import (
	"errors"
	"testing"
)

func TestBoundedReturnsTheProbesAnswer(t *testing.T) {
	want := errors.New("no")
	if err := Bounded(func() error { return want }); !errors.Is(err, want) {
		t.Fatalf("want the probe's error, got %v", err)
	}
	if err := Bounded(func() error { return nil }); err != nil {
		t.Fatalf("want nil, got %v", err)
	}
}

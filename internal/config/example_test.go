package config

import (
	"os"
	"testing"
)

// TestExampleConfigIsValid keeps deploy/aigw.example.yaml valid as the schema changes.
func TestExampleConfigIsValid(t *testing.T) {
	b, err := os.ReadFile("../../deploy/aigw.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(b); err != nil {
		t.Fatal(err)
	}
}

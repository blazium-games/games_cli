package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestEmitOrPrintShowsTheResultWithoutJSON(t *testing.T) {
	oldOut, oldJSON := stdout, jsonOutput
	defer func() { stdout, jsonOutput = oldOut, oldJSON }()

	result := map[string]any{"uid": "k1", "secret": "mk_secret_value"}

	var plain bytes.Buffer
	stdout, jsonOutput = &plain, false
	if err := emitOrPrint(result); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plain.String(), "mk_secret_value") || !strings.Contains(plain.String(), "\n  \"uid\": \"k1\"") {
		t.Fatalf("without --json the result is printed indented, got %q", plain.String())
	}

	var asJSON bytes.Buffer
	stdout, jsonOutput = &asJSON, true
	if err := emitOrPrint(result); err != nil {
		t.Fatal(err)
	}
	if plain.String() != asJSON.String() {
		t.Fatalf("--json and plain output differ:\n%s\n%s", plain.String(), asJSON.String())
	}
}

func TestEmitOrPrintMakesServerTextInert(t *testing.T) {
	oldOut, oldJSON := stdout, jsonOutput
	defer func() { stdout, jsonOutput = oldOut, oldJSON }()
	var buf bytes.Buffer
	stdout, jsonOutput = &buf, false
	if err := emitOrPrint(map[string]any{"name": "x\u202ey"}); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsRune(buf.String(), '\u202e') {
		t.Fatalf("a bidi override reached the terminal: %q", buf.String())
	}
}

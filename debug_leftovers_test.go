package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDebugLeftoverWarning(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	const native = "Microsoft C/C++ MSF 7.00\r\n\x1aDS\x00\x00\x00"
	exe := write("Game.exe", "MZ")
	managed := write("Game_Data/Managed/Assembly-CSharp.pdb", "BSJB\x01\x00\x01\x00")
	empty := write("empty.pdb", "")
	similar := write("BackUp/save.dat", "x")
	pdb := write("GameAssembly.PDB", native)
	backup := write("Game_BackUpThisFolder_ButDontShipItWithYourGame/il2cppOutput/a.cpp", "int a;")

	if got := debugLeftoverWarning([]string{exe, managed, empty, similar, filepath.Join(dir, "gone.pdb")}); got != "" {
		t.Fatalf("warned about a clean build: %s", got)
	}
	got := debugLeftoverWarning([]string{exe, managed, pdb, backup})
	if !strings.Contains(got, pdb) || !strings.Contains(got, backup) || strings.Contains(got, managed) || strings.Contains(got, "more") {
		t.Fatalf("got %q", got)
	}
	if got := debugLeftoverWarning([]string{pdb, pdb, pdb, pdb, pdb}); !strings.Contains(got, "and 2 more") {
		t.Fatalf("got %q", got)
	}
}

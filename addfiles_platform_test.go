package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

const addFilesTemplate = `version: v1
spec: addfiles
asset:
  type: game
  version: 1.0.0
  files:
    - file: art.txt
`

func readAddFilesTarget(t *testing.T, filename string, args ...string) (*ParsedConfig, error) {
	t.Helper()
	cmd := &cobra.Command{}
	for _, name := range []string{"asset", "os", "arch", "channel"} {
		cmd.Flags().String(name, addfilesCmd.Flags().Lookup(name).DefValue, "")
	}
	if err := cmd.Flags().Parse(append([]string{"--asset", filename}, args...)); err != nil {
		t.Fatal(err)
	}
	return addFilesConfig(cmd)
}

func TestAddFilesExplicitPlatform(t *testing.T) {
	const host = "  os: windows\n  arch: x86_64\n"
	const saved = host + "  channel: stable\n"
	for _, tc := range []struct {
		name, fields string
		args         []string
		want         PlatformSpec
	}{
		{"shared dev", host, []string{"--channel", "dev"}, PlatformSpec{OS: "windows", Arch: "x86_64", Channel: "dev"}},
		{"shared beta", host, []string{"--channel=beta"}, PlatformSpec{OS: "windows", Arch: "x86_64", Channel: "beta"}},
		{"override saved target", saved, []string{"--channel", " DEV "}, PlatformSpec{OS: "windows", Arch: "x86_64", Channel: "dev"}},
		{"unchanged saved target", saved, nil, PlatformSpec{OS: "windows", Arch: "x86_64", Channel: "stable"}},
		{"flags only", "", []string{"--os", "linux", "--arch", "aarch64", "--channel", "beta"}, PlatformSpec{OS: "linux", Arch: "arm64", Channel: "beta"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := readAddFilesTarget(t, writeYAML(t, addFilesTemplate+tc.fields), tc.args...)
			if err != nil {
				t.Fatal(err)
			}
			a := cfg.FilesAsset
			if got := (PlatformSpec{OS: a.OS, Arch: a.Arch, Channel: a.Channel}); got != tc.want {
				t.Errorf("selected %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestAddFilesRejectsInvalidTarget(t *testing.T) {
	const host = addFilesTemplate + "  os: windows\n  arch: x86_64\n"
	const saved = host + "  channel: stable\n"
	for _, tc := range []struct {
		name, manifest string
		args           []string
		want           string
	}{
		{"no channel", host, nil, "asset.channel"},
		{"blank YAML", host + "  channel: '  '\n", nil, "asset.channel"},
		{"empty flag", saved, []string{"--channel="}, "asset.channel"},
		{"blank flag", saved, []string{"--channel", "  "}, "asset.channel"},
		{"empty arch", saved, []string{"--arch="}, "asset.arch"},
		{"empty os", saved, []string{"--os="}, "asset.os"},
		{"unsupported spec", strings.Replace(saved, "spec: addfiles", "spec: other", 1), []string{"--channel", "dev"}, "invalid spec"},
		{"unsupported version", strings.Replace(saved, "version: v1", "version: v2", 1), []string{"--channel", "dev"}, "unsupported version"},
		{"invalid name", saved, []string{"--channel", "bad/name"}, "invalid"},
		{"missing os", addFilesTemplate, []string{"--channel", "dev"}, "asset.os"},
		{"missing arch", addFilesTemplate + "  os: linux\n", []string{"--channel", "dev"}, "asset.arch"},
		{"missing files", strings.Replace(saved, "- file: art.txt", "[]", 1), []string{"--channel", "beta"}, "asset.files"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := readAddFilesTarget(t, writeYAML(t, tc.manifest), tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestAddFilesFlagsStayLocal(t *testing.T) {
	f := writeYAML(t, addFilesTemplate+"  os: linux\n  arch: arm64\n")
	for _, ch := range []string{"dev", "beta"} {
		cfg, err := readAddFilesTarget(t, f, "--channel", ch)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.FilesAsset.Channel != ch {
			t.Errorf("wanted %s for this run", ch)
		}
		if _, err := ParseYAML(f); err == nil || !strings.Contains(err.Error(), "asset.channel") {
			t.Fatalf("manifest without flags must still require a channel, got %v", err)
		}
	}
}

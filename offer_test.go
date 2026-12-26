package main

import (
	"strings"
	"testing"
)

func fieldValue(fields []formField, name string) (string, bool) {
	for _, f := range fields {
		if f.Name == name {
			return f.Value, true
		}
	}
	return "", false
}

func TestUploadSendsNoOfferUnlessAsked(t *testing.T) {
	u := buildFileUpload{BuildID: "b1", Platform: PlatformSpec{OS: "web", Arch: "wasm32", Channel: "stable"}, Checksum: "c"}
	for _, name := range []string{"is_demo", "for_sale", "price_cents", "designations", "embed_supported"} {
		if _, ok := fieldValue(u.fields(), name); ok {
			t.Fatalf("%s sent without being asked, which would clear what the publisher saved", name)
		}
	}
	if offerFrom(&FilesAsset{OS: "web"}) != nil {
		t.Fatal("an empty spec produced an offer")
	}
}

func TestNewerEngineIsLeftToTheUploadService(t *testing.T) {
	if err := requireWebPack("web", "blazium", "99.0.1", "web_nothreads"); err != nil {
		t.Fatalf("a newer engine was refused: %v", err)
	}
	for _, pack := range [][3]string{{"blazium", "99.0.1", "web_nothread"}, {"blazum", "99.0.1", "web_nothreads"}} {
		if err := requireWebPack("web", pack[0], pack[1], pack[2]); err == nil {
			t.Fatalf("a wrong name passed: %v", pack)
		}
	}
}

func TestWebPackAndExportTargetsAreSent(t *testing.T) {
	if err := requireWebPack("web", "unity", "*", "webgl"); err != nil {
		t.Fatal(err)
	}
	if err := requireWebPack("web", "unreal", "5.9", "webgpu"); err != nil {
		t.Fatal(err)
	}
	if err := requireWebPack("web", "web", "1", "defold"); err != nil {
		t.Fatal(err)
	}
	if err := validateWebPackFields("web", "browser", "itch,poki"); err != nil {
		t.Fatal(err)
	}
	if err := validateWebPackFields("web", "tiktok", "itch"); err == nil {
		t.Fatal("a mini-game pack accepted an export target")
	}
	u := buildFileUpload{
		BuildID: "b1", Platform: PlatformSpec{OS: "web", Arch: "wasm32", Channel: "stable"}, Checksum: "c",
		WebEngine: "unity", WebVersion: "*", WebVariant: "webgl", WebPack: "browser", ExportTargets: "itch",
	}
	if v, ok := fieldValue(u.fields(), "web_pack"); !ok || v != "browser" {
		t.Fatalf("web_pack = %q, %v", v, ok)
	}
	if v, ok := fieldValue(u.fields(), "export_targets"); !ok || v != "itch" {
		t.Fatalf("export_targets = %q, %v", v, ok)
	}
	plain := buildFileUpload{BuildID: "b1", Platform: PlatformSpec{OS: "web", Arch: "wasm32", Channel: "stable"}, Checksum: "c"}
	if v, ok := fieldValue(plain.fields(), "web_pack"); !ok || v != "browser" {
		t.Fatalf("default web_pack = %q, %v", v, ok)
	}
}

func TestDemoFlagIsSentWithTheFile(t *testing.T) {
	asset := &FilesAsset{OS: "web", Demo: true}
	u := buildFileUpload{BuildID: "b1", Platform: PlatformSpec{OS: "web", Arch: "wasm32", Channel: "stable"}, Checksum: "c", Offer: offerFrom(asset)}
	if v, ok := fieldValue(u.fields(), "is_demo"); !ok || v != "1" {
		t.Fatalf("is_demo = %q, %v", v, ok)
	}
	if v, _ := fieldValue(u.fields(), "for_sale"); v != "0" {
		t.Fatalf("for_sale = %q", v)
	}
}

func TestValidateOfferRefusesWhatTheServiceRefuses(t *testing.T) {
	cases := []struct {
		name  string
		asset FilesAsset
		want  string
	}{
		{"demo on a download", FilesAsset{OS: "windows", Demo: true}, "needs os web"},
		{"priced demo", FilesAsset{OS: "web", Demo: true, PriceCents: 100}, "cannot be priced"},
		{"sale without price", FilesAsset{OS: "web", ForSale: true}, "needs --price-cents"},
		{"priced embed", FilesAsset{OS: "web", EmbedSupported: true, ForSale: true, PriceCents: 5}, "cannot be priced"},
		{"negative price", FilesAsset{OS: "web", PriceCents: -1}, "zero or more"},
	}
	for _, c := range cases {
		a := c.asset
		err := validateOffer(&a)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
	ok := FilesAsset{OS: "web", Demo: true}
	if err := validateOffer(&ok); err != nil {
		t.Fatalf("plain web demo refused: %v", err)
	}
}

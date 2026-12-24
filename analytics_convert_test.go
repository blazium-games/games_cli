package main

import (
	"testing"
)

func TestAnalyticsConvertCSVToReferences(t *testing.T) {
	csvData := []byte("id,name,category,image_url,damage\nsword_01,Iron Sword,weapon,https://cdn.blazium.app/sword.png,25\npotion_hp,Health Potion,consumable,https://cdn.blazium.app/hp.png,0\n")
	recs, err := parseRecordsFromBytes(csvData, "csv")
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	refs, _, err := convertRecordsToReferences(recs, "item", "id", "name", "image_url", "category", false)
	if err != nil {
		t.Fatalf("convert refs: %v", err)
	}
	if len(refs) != 2 || refs[0].EntityID != "sword_01" || refs[0].Name != "Iron Sword" {
		t.Fatalf("unexpected refs: %+v", refs)
	}
}

func TestAnalyticsConvertINIToReferences(t *testing.T) {
	iniData := []byte("[lvl_01]\nname=Forest Clearing\ncategory=campaign\ndifficulty=easy\n")
	recs, err := parseRecordsFromBytes(iniData, "ini")
	if err != nil {
		t.Fatalf("parse ini: %v", err)
	}
	refs, _, err := convertRecordsToReferences(recs, "level", "id", "name", "image_url", "category", false)
	if err != nil {
		t.Fatalf("convert ini refs: %v", err)
	}
	if len(refs) != 1 || refs[0].EntityID != "lvl_01" || refs[0].Name != "Forest Clearing" {
		t.Fatalf("unexpected ini refs: %+v", refs)
	}
}

func TestAnalyticsConvertDepth2EnforcementAndFlatten(t *testing.T) {
	deepJSON := []byte(`[{"id":"boss_1","name":"Dragon","stats":{"combat":{"fire":99}}}]`)
	recs, err := parseRecordsFromBytes(deepJSON, "json")
	if err != nil {
		t.Fatalf("parse json: %v", err)
	}
	if _, _, err := convertRecordsToReferences(recs, "enemy", "id", "name", "image_url", "category", false); err == nil {
		t.Fatal("expected error for object depth > 2 without --flatten")
	}
	refs, _, err := convertRecordsToReferences(recs, "enemy", "id", "name", "image_url", "category", true)
	if err != nil {
		t.Fatalf("expected flatten to succeed: %v", err)
	}
	if objectDepth(refs[0].Attributes, 0) > analyticsMaxObjectDepth {
		t.Fatalf("flattened attributes still exceed depth 2: %+v", refs[0].Attributes)
	}
}

func TestAnalyticsConvertYAMLToSchema(t *testing.T) {
	ymlData := []byte("- event: quest_complete\n  quest_id: q_intro\n  duration_ms: 4200\n  perfect: true\n")
	recs, err := parseRecordsFromBytes(ymlData, "yaml")
	if err != nil {
		t.Fatalf("parse yaml: %v", err)
	}
	schemas, _, err := convertRecordsToSchemas(recs, false)
	if err != nil {
		t.Fatalf("convert schemas: %v", err)
	}
	if len(schemas) != 1 || schemas[0].EventName != "quest_complete" || len(schemas[0].Fields) != 3 {
		t.Fatalf("unexpected schemas: %+v", schemas)
	}
}

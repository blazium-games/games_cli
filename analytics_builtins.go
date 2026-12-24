package main

// Canonical built-in game analytics events catalog, matching Blazium Games'
// built-in event fields and constraints.

type analyticsFieldDef struct {
	Name         string   `json:"name"`
	Type         string   `json:"type"`
	Required     bool     `json:"required,omitempty"`
	EnumValues   []string `json:"enum_values,omitempty"`
	Format       string   `json:"format,omitempty"`
	Description  string   `json:"description,omitempty"`
	RefEntity    string   `json:"ref_entity_type,omitempty"`
	Min          *float64 `json:"min,omitempty"`
	ExclusiveMin *float64 `json:"exclusive_min,omitempty"`
	Max          *float64 `json:"max,omitempty"`
	MinLength    int      `json:"min_length,omitempty"`
	MaxLength    int      `json:"max_length,omitempty"`
}

type analyticsEventDef struct {
	Name        string              `json:"event_name"`
	Category    string              `json:"category,omitempty"`
	Description string              `json:"description,omitempty"`
	Builtin     bool                `json:"builtin,omitempty"`
	Enabled     bool                `json:"enabled"`
	Fields      []analyticsFieldDef `json:"fields"`
}

func fptr(v float64) *float64 { return &v }

// standardLifecycleEvents are the engine/plugin launch health events accepted
// by the public launch route and Analytics module.
var standardLifecycleEvents = []string{
	"session_start",
	"boot_ok",
	"first_input",
	"session_end",
	"quit",
}

// builtinAnalyticsEvents returns the 14 canonical built-in game events.
func builtinAnalyticsEvents() []analyticsEventDef {
	return []analyticsEventDef{
		{
			Name:        "level_start",
			Category:    "progression",
			Description: "Recorded when a player begins a level or stage.",
			Builtin:     true,
			Enabled:     true,
			Fields: []analyticsFieldDef{
				{Name: "level", Type: "string", Required: true, MinLength: 1, MaxLength: 128, Description: "Level identifier."},
				{Name: "world", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional world or chapter identifier."},
				{Name: "stage", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional stage or sub-area identifier."},
				{Name: "score", Type: "float", Min: fptr(-1e12), Max: fptr(1e12), Description: "Optional score at level start."},
				{Name: "attempt", Type: "int", Min: fptr(1), Max: fptr(1e6), Description: "1-based attempt number."},
				{Name: "seconds", Type: "float", Min: fptr(0), Max: fptr(604800), Description: "Optional elapsed duration in seconds."},
				{Name: "reason", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional start context or trigger."},
			},
		},
		{
			Name:        "level_complete",
			Category:    "progression",
			Description: "Recorded when a player finishes a level or stage.",
			Builtin:     true,
			Enabled:     true,
			Fields: []analyticsFieldDef{
				{Name: "level", Type: "string", Required: true, MinLength: 1, MaxLength: 128, Description: "Level identifier."},
				{Name: "world", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional world or chapter identifier."},
				{Name: "stage", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional stage or sub-area identifier."},
				{Name: "score", Type: "float", Min: fptr(-1e12), Max: fptr(1e12), Description: "Score achieved in the level."},
				{Name: "attempt", Type: "int", Min: fptr(1), Max: fptr(1e6), Description: "1-based attempt number."},
				{Name: "seconds", Type: "float", Min: fptr(0), Max: fptr(604800), Description: "Time spent completing the level in seconds."},
				{Name: "reason", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional completion outcome or bonus reason."},
			},
		},
		{
			Name:        "level_fail",
			Category:    "progression",
			Description: "Recorded when a player fails or abandons a level.",
			Builtin:     true,
			Enabled:     true,
			Fields: []analyticsFieldDef{
				{Name: "level", Type: "string", Required: true, MinLength: 1, MaxLength: 128, Description: "Level identifier."},
				{Name: "world", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional world or chapter identifier."},
				{Name: "stage", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional stage or sub-area identifier."},
				{Name: "score", Type: "float", Min: fptr(-1e12), Max: fptr(1e12), Description: "Score at the time of failure."},
				{Name: "attempt", Type: "int", Min: fptr(1), Max: fptr(1e6), Description: "1-based attempt number."},
				{Name: "seconds", Type: "float", Min: fptr(0), Max: fptr(604800), Description: "Time spent before failing in seconds."},
				{Name: "reason", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional failure cause (for example timeout, died, quit)."},
			},
		},
		{
			Name:        "item_acquired",
			Category:    "inventory",
			Description: "Recorded when a player receives an in-game item.",
			Builtin:     true,
			Enabled:     true,
			Fields: []analyticsFieldDef{
				{Name: "item_id", Type: "string", Required: true, MinLength: 1, MaxLength: 128, Description: "Item identifier."},
				{Name: "item_type", Type: "string", MinLength: 1, MaxLength: 64, Description: "Optional item category or class."},
				{Name: "amount", Type: "int", Min: fptr(1), Max: fptr(1e9), Description: "Quantity acquired (whole number above 0)."},
				{Name: "source", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional acquisition source (for example loot, quest, craft)."},
			},
		},
		{
			Name:        "item_used",
			Category:    "inventory",
			Description: "Recorded when a player consumes, equips, or uses an in-game item.",
			Builtin:     true,
			Enabled:     true,
			Fields: []analyticsFieldDef{
				{Name: "item_id", Type: "string", Required: true, MinLength: 1, MaxLength: 128, Description: "Item identifier."},
				{Name: "item_type", Type: "string", MinLength: 1, MaxLength: 64, Description: "Optional item category or class."},
				{Name: "amount", Type: "int", Min: fptr(1), Max: fptr(1e9), Description: "Quantity used (whole number above 0)."},
				{Name: "source", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional usage context."},
			},
		},
		{
			Name:        "currency_earned",
			Category:    "economy",
			Description: "Recorded when a player earns virtual in-game currency.",
			Builtin:     true,
			Enabled:     true,
			Fields: []analyticsFieldDef{
				{Name: "currency", Type: "string", Required: true, MinLength: 1, MaxLength: 64, Description: "In-game virtual currency name (for example gold, gems)."},
				{Name: "amount", Type: "float", Required: true, ExclusiveMin: fptr(0), Max: fptr(1e12), Description: "Amount earned, strictly above 0."},
				{Name: "item_type", Type: "string", MinLength: 1, MaxLength: 64, Description: "Optional source item or reward type."},
				{Name: "item_id", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional source item or reward identifier."},
				{Name: "balance", Type: "float", Min: fptr(0), Max: fptr(1e12), Description: "Optional resulting player currency balance."},
			},
		},
		{
			Name:        "currency_spent",
			Category:    "economy",
			Description: "Recorded when a player spends virtual in-game currency.",
			Builtin:     true,
			Enabled:     true,
			Fields: []analyticsFieldDef{
				{Name: "currency", Type: "string", Required: true, MinLength: 1, MaxLength: 64, Description: "In-game virtual currency name (for example gold, gems)."},
				{Name: "amount", Type: "float", Required: true, ExclusiveMin: fptr(0), Max: fptr(1e12), Description: "Amount spent, strictly above 0."},
				{Name: "item_type", Type: "string", MinLength: 1, MaxLength: 64, Description: "Optional purchased item category."},
				{Name: "item_id", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional purchased item identifier."},
				{Name: "balance", Type: "float", Min: fptr(0), Max: fptr(1e12), Description: "Optional resulting player currency balance."},
			},
		},
		{
			Name:        "match_start",
			Category:    "match",
			Description: "Recorded when a multiplayer or competitive match starts.",
			Builtin:     true,
			Enabled:     true,
			Fields: []analyticsFieldDef{
				{Name: "mode", Type: "string", MinLength: 1, MaxLength: 64, Description: "Game mode identifier."},
				{Name: "map", Type: "string", MinLength: 1, MaxLength: 128, Description: "Map or arena identifier."},
				{Name: "result", Type: "string", MinLength: 1, MaxLength: 64, Description: "Optional match outcome."},
				{Name: "score", Type: "float", Min: fptr(-1e12), Max: fptr(1e12), Description: "Optional starting score."},
				{Name: "seconds", Type: "float", Min: fptr(0), Max: fptr(604800), Description: "Optional match duration in seconds."},
				{Name: "players", Type: "int", Min: fptr(1), Max: fptr(1e5), Description: "Number of players in the match."},
			},
		},
		{
			Name:        "match_end",
			Category:    "match",
			Description: "Recorded when a multiplayer or competitive match ends.",
			Builtin:     true,
			Enabled:     true,
			Fields: []analyticsFieldDef{
				{Name: "mode", Type: "string", MinLength: 1, MaxLength: 64, Description: "Game mode identifier."},
				{Name: "map", Type: "string", MinLength: 1, MaxLength: 128, Description: "Map or arena identifier."},
				{Name: "result", Type: "string", MinLength: 1, MaxLength: 64, Description: "Match outcome (for example win, loss, draw)."},
				{Name: "score", Type: "float", Min: fptr(-1e12), Max: fptr(1e12), Description: "Final player or team score."},
				{Name: "seconds", Type: "float", Min: fptr(0), Max: fptr(604800), Description: "Match duration in seconds."},
				{Name: "players", Type: "int", Min: fptr(1), Max: fptr(1e5), Description: "Number of players in the match."},
			},
		},
		{
			Name:        "tutorial_step",
			Category:    "onboarding",
			Description: "Recorded as a player progresses through onboarding or tutorial steps.",
			Builtin:     true,
			Enabled:     true,
			Fields: []analyticsFieldDef{
				{Name: "step", Type: "int", Required: true, Min: fptr(0), Max: fptr(1e4), Description: "Ordered tutorial step index."},
				{Name: "name", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional step name."},
				{Name: "completed", Type: "bool", Description: "Whether the step was completed."},
			},
		},
		{
			Name:        "ui_action",
			Category:    "ui",
			Description: "Recorded when a player interacts with a UI control or opens a screen.",
			Builtin:     true,
			Enabled:     true,
			Fields: []analyticsFieldDef{
				{Name: "name", Type: "string", Required: true, MinLength: 1, MaxLength: 128, Description: "Action or control identifier."},
				{Name: "screen", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional screen or menu name."},
			},
		},
		{
			Name:        "purchase",
			Category:    "monetization",
			Description: "Recorded when a real-money purchase completes inside the game.",
			Builtin:     true,
			Enabled:     true,
			Fields: []analyticsFieldDef{
				{Name: "currency", Type: "string", Required: true, MinLength: 3, MaxLength: 3, Format: "iso_4217", Description: "3-letter uppercase ISO 4217 currency code (for example USD, EUR)."},
				{Name: "amount", Type: "currency_cents", Required: true, Min: fptr(1), Max: fptr(1e9), Description: "Purchase amount in minor currency units (cents), integer above 0."},
				{Name: "item_id", Type: "string", Required: true, MinLength: 1, MaxLength: 128, Description: "Purchased product or item identifier."},
				{Name: "item_type", Type: "string", MinLength: 1, MaxLength: 64, Description: "Optional product category."},
				{Name: "place", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional in-game storefront or placement (for example shop, end_of_level)."},
				{Name: "store", Type: "string", MinLength: 1, MaxLength: 64, Description: "Optional payment store (for example blazium, steam, apple, google_play)."},
				{Name: "transaction_id", Type: "string", MinLength: 1, MaxLength: 256, Description: "Optional store transaction or receipt identifier."},
			},
		},
		{
			Name:        "ad_event",
			Category:    "ads",
			Description: "Recorded for ad lifecycle events such as requests, impressions, clicks, rewards, and failures.",
			Builtin:     true,
			Enabled:     true,
			Fields: []analyticsFieldDef{
				{Name: "action", Type: "enum", Required: true, EnumValues: []string{"request", "loaded", "shown", "clicked", "reward", "failed"}, Description: "Ad lifecycle action."},
				{Name: "ad_type", Type: "enum", Required: true, EnumValues: []string{"banner", "interstitial", "rewarded", "rewarded_video", "playable", "offerwall", "app_open", "native"}, Description: "Ad format type."},
				{Name: "network", Type: "string", MinLength: 1, MaxLength: 64, Description: "Optional ad mediation or network name."},
				{Name: "placement", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional in-game ad placement name."},
				{Name: "revenue", Type: "float", Min: fptr(0), Max: fptr(1e6), Description: "Optional impression revenue in currency units."},
				{Name: "currency", Type: "string", MinLength: 3, MaxLength: 3, Format: "iso_4217", Description: "Optional 3-letter uppercase ISO 4217 currency code for revenue."},
				{Name: "reason", Type: "string", MinLength: 1, MaxLength: 128, Description: "Optional failure or skip reason."},
				{Name: "seconds", Type: "float", Min: fptr(0), Max: fptr(3600), Description: "Optional ad playback duration in seconds."},
			},
		},
		{
			Name:        "error_event",
			Category:    "errors",
			Description: "Recorded for non-crash runtime errors reported by the game client or server. Script errors are reported separately.",
			Builtin:     true,
			Enabled:     true,
			Fields: []analyticsFieldDef{
				{Name: "severity", Type: "enum", Required: true, EnumValues: []string{"debug", "info", "warning", "error", "critical"}, Description: "Error severity level."},
				{Name: "message", Type: "string", Required: true, MinLength: 1, MaxLength: 1024, Description: "Human-readable error message."},
				{Name: "where", Type: "string", MinLength: 1, MaxLength: 256, Description: "Optional subsystem, scene, or source location."},
			},
		},
	}
}

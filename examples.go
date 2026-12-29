package main

import (
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

// commandExamples are the --help examples for commands that do not carry their
// own Example. They are kept together so the published command reference
// (games_docs, docs/cli/reference) and --help show the same lines, and so a
// test can fail when a new command has none. The key is the command path
// without "chauffeur".
var commandExamples = map[string][]string{
	"delivery status": {"chauffeur delivery status google-play --game 6ba7b810-9dad-11d1-80b4-00c04fd430c8 --channel dev"},
	"delivery push":   {"chauffeur delivery push google-play --game 6ba7b810-9dad-11d1-80b4-00c04fd430c8 --channel dev --app-id games.example.starfall --credential-file /private/play.json"},
	"delivery remove": {"chauffeur delivery remove google-play --game 6ba7b810-9dad-11d1-80b4-00c04fd430c8 --channel dev --confirm"},

	"auth login":      {"chauffeur auth login --game starfall"},
	"auth status":     {"chauffeur auth status --game starfall"},
	"auth logout":     {"chauffeur auth logout --game starfall"},
	"repo request":    {"chauffeur repo request --game starfall"},
	"repo status":     {"chauffeur repo status --game starfall"},
	"repo connect":    {"chauffeur repo connect --game starfall"},
	"repo clone":      {"chauffeur repo clone --game starfall"},
	"repo push":       {"chauffeur repo push --game starfall"},
	"repo fetch":      {"chauffeur repo fetch --game starfall"},
	"repo head":       {"chauffeur repo head --game 6ba7b810-9dad-11d1-80b4-00c04fd430c8 --branch main --json"},
	"repo pull":       {"chauffeur repo pull --game starfall"},
	"bugs log":        {"chauffeur bugs log bug_11111111-1111-4111-8111-111111111111 --out game.log"},
	"bugs pull":       {"chauffeur bugs pull bug_11111111-1111-4111-8111-111111111111 --dir ./bugs", "chauffeur bugs pull bug_11111111-1111-4111-8111-111111111111 --dir ./bugs --with-crash"},
	"bugs screenshot": {"chauffeur bugs screenshot bug_11111111-1111-4111-8111-111111111111 --out shot.png"},

	"completion bash":       {"source <(chauffeur completion bash)", "chauffeur completion bash --no-descriptions > /etc/bash_completion.d/chauffeur"},
	"completion fish":       {"chauffeur completion fish | source", "chauffeur completion fish > ~/.config/fish/completions/chauffeur.fish"},
	"completion powershell": {"chauffeur completion powershell | Out-String | Invoke-Expression"},
	"completion zsh":        {"source <(chauffeur completion zsh)", "chauffeur completion zsh > \"${fpath[1]}/_chauffeur\""},

	"items create": {
		"chauffeur items create --itemdef 1001 --name \"Iron Sword\" --platform-type melee --tradable",
		"chauffeur items create --itemdef 2001 --name Gem --socketable --sockets 2 --accepts '[\"jewelry\"]' --unique",
	},
	"items edit":   {"chauffeur items edit --itemdef 1001 --name \"Steel Sword\" --stats '{\"damage\":12}'"},
	"items give":   {"chauffeur items give --itemdef 1001 --to alice --to bob@example.com --quantity 2 --request launch-gift-001"},
	"items icon":   {"chauffeur items icon --itemdef 1001 --file art/iron-sword.png"},
	"items list":   {"chauffeur items list", "chauffeur items list --cursor <next> --json"},
	"items schema": {"chauffeur items schema", "chauffeur items schema --mode addon"},
	"items set":    {"chauffeur items set --name \"Iron Set\" --pieces '[1001,1002,1003]' --bonus '{\"armor\":5}'"},

	"lobby analytics": {"chauffeur lobby analytics", "chauffeur lobby analytics --json"},
	"lobby audit":     {"chauffeur lobby audit --limit 20", "chauffeur lobby audit --before <next_before>"},
	"lobby config delete": {
		"chauffeur lobby config delete motd --channel beta",
	},
	"lobby config get": {"chauffeur lobby config get", "chauffeur lobby config get --json"},
	"lobby config set": {
		"chauffeur lobby config set motd '\"Welcome\"' --public",
		"chauffeur lobby config set max_party 4 --channel beta",
	},
	"lobby data delete": {"chauffeur lobby data delete round --scope lobby --lobby lobby_123"},
	"lobby data export": {"chauffeur lobby data export --scope global --out lobby-data.json", "chauffeur lobby data export --scope channel --channel beta --prefix season:"},
	"lobby data get":    {"chauffeur lobby data get best_time --scope user --user 5f1c2d3e-0000-4000-8000-000000000000"},
	"lobby data list":   {"chauffeur lobby data list --scope channel --channel stable --prefix season:", "chauffeur lobby data list --limit 200 --json"},
	"lobby data reset": {
		"chauffeur lobby data reset --scope lobby --lobby lobby_123 --dry-run --confirm <game id>",
		"chauffeur lobby data reset --scope global --prefix season: --confirm <game id>",
	},
	"lobby data set": {"chauffeur lobby data set motd '\"hello\"' --scope global", "chauffeur lobby data set cooldown 30 --scope user --user 5f1c2d3e-0000-4000-8000-000000000000 --ttl 3600"},
	"lobby list":     {"chauffeur lobby list", "chauffeur lobby list --json"},
	"lobby publish":  {"chauffeur lobby publish --dir lobby", "chauffeur lobby publish --dir lobby --type scripted"},
	"lobby secret delete": {
		"chauffeur lobby secret delete shop_hook",
	},
	"lobby secret list": {"chauffeur lobby secret list"},
	"lobby secret set": {
		"printf '%s' \"$SHOP_SECRET\" | chauffeur lobby secret set shop_hook",
		"chauffeur --secret-stdin lobby secret set shop_hook --from-file shop-secret.txt",
	},
	"lobby set":    {"chauffeur lobby set --enabled true --type scripted", "chauffeur lobby set --ice false"},
	"lobby status": {"chauffeur lobby status", "chauffeur lobby status --json"},
	"lobby usage":  {"chauffeur lobby usage", "chauffeur lobby usage --json"},

	"mint-key create": {"chauffeur mint-key create --name \"Season server\""},
	"mint-key list":   {"chauffeur mint-key list", "chauffeur mint-key list --cursor <next>"},
	"mint-key rename": {"chauffeur mint-key rename --id 5f1c2d3e-0000-4000-8000-000000000000 --name \"Season 2 server\""},
	"mint-key revoke": {"chauffeur mint-key revoke --id 5f1c2d3e-0000-4000-8000-000000000000"},

	"patron get":  {"chauffeur patron get alice"},
	"patron list": {"chauffeur patron list", "chauffeur patron list --json"},
	"patron post create": {
		"chauffeur patron post create --title Hello --body \"A note\" --status published --visibility public",
		"chauffeur patron post create --title \"Early build\" --body \"Notes\" --visibility tiers --tier <tier-uid>",
	},
	"patron post delete": {"chauffeur patron post delete <uid>"},
	"patron post update": {"chauffeur patron post update <uid> --title Hello --visibility tiers --tier <tier-uid>"},
	"patron posts":       {"chauffeur patron posts", "chauffeur patron posts --json"},
	"patron status":      {"chauffeur patron status", "chauffeur patron status --developer alice"},
	"patron tier create": {
		"chauffeur patron tier create --name Supporter --rank 1 --price-cents 500 --billing monthly",
		"chauffeur patron tier create --name Founder --rank 3 --price-cents 5000 --billing once --unlock lifetime",
	},
	"patron tier delete": {"chauffeur patron tier delete <uid>"},
	"patron tier update": {"chauffeur patron tier update <uid> --name Supporter --price-cents 700 --active true"},
	"patron tiers":       {"chauffeur patron tiers", "chauffeur patron tiers --json"},

	"progress apply": {"chauffeur progress apply --file progress.yml", "chauffeur progress apply --file progress.yml --json"},
	"progress show":  {"chauffeur progress show", "chauffeur progress show --json"},

	"sapi activate":  {"chauffeur sapi activate <checksum> --channel beta", "chauffeur sapi activate none --channel beta"},
	"sapi analytics": {"chauffeur sapi analytics", "chauffeur sapi analytics --json"},
	"sapi audit":     {"chauffeur sapi audit --limit 20", "chauffeur sapi audit --before <next_before>"},
	"sapi config delete": {
		"chauffeur sapi config delete motd --channel beta",
	},
	"sapi config get": {"chauffeur sapi config get", "chauffeur sapi config get --json"},
	"sapi config set": {
		"chauffeur sapi config set motd '\"Double XP this weekend\"' --public",
		"chauffeur sapi config set max_lives 5 --channel beta",
	},
	"sapi data copy":   {"chauffeur sapi data copy --channel stable --to beta", "chauffeur sapi data copy --channel stable --to beta --prefix season:"},
	"sapi data delete": {"chauffeur sapi data delete best --scope user --user 5f1c2d3e-0000-4000-8000-000000000000"},
	"sapi data export": {"chauffeur sapi data export --scope global --out data.json", "chauffeur sapi data export --scope channel --channel beta --prefix season:"},
	"sapi data get":    {"chauffeur sapi data get best --scope user --user 5f1c2d3e-0000-4000-8000-000000000000"},
	"sapi data import": {"chauffeur sapi data import data.json --scope global", "chauffeur sapi data import data.json --scope channel --channel beta"},
	"sapi data list":   {"chauffeur sapi data list --scope channel --channel stable --prefix season:", "chauffeur sapi data list --limit 200 --json"},
	"sapi data reset": {
		"chauffeur sapi data reset --scope channel --channel beta --dry-run --confirm <game id>",
		"chauffeur sapi data reset --scope global --prefix season: --confirm <game id>",
	},
	"sapi data set": {"chauffeur sapi data set motd '\"hello\"' --scope global", "chauffeur sapi data set cooldown 30 --scope user --user 5f1c2d3e-0000-4000-8000-000000000000 --ttl 3600"},
	"sapi dev":      {"chauffeur sapi dev --dir sapi --channel dev", "chauffeur sapi dev --dir sapi --channel beta --plan premium"},
	"sapi feature add": {
		"chauffeur sapi feature add daily wheel --dir sapi",
		"chauffeur sapi feature add quests --dir sapi --force",
	},
	"sapi feature disable": {"chauffeur sapi feature disable wheel", "chauffeur sapi feature disable economy --cascade"},
	"sapi feature enable":  {"chauffeur sapi feature enable daily"},
	"sapi feature history": {"chauffeur sapi feature history", "chauffeur sapi feature history --json"},
	"sapi feature status":  {"chauffeur sapi feature status", "chauffeur sapi feature status --json"},
	"sapi features":        {"chauffeur sapi features", "chauffeur sapi features --json"},
	"sapi init":            {"chauffeur sapi init --dir sapi", "chauffeur sapi init --dir sapi --features hub,daily,wheel"},
	"sapi logs": {
		"chauffeur sapi logs --level error --since 2h",
		"chauffeur sapi logs --logic daily_claim --channel beta --limit 50",
		"chauffeur sapi logs --request-id req_123",
	},
	"sapi packs":     {"chauffeur sapi packs", "chauffeur sapi packs --json"},
	"sapi publish":   {"chauffeur sapi publish --dir sapi --channel stable", "chauffeur sapi publish --dir sapi --channel beta --activate"},
	"sapi pull":      {"chauffeur sapi pull --dir sapi", "chauffeur sapi pull latest --dir sapi --channel beta", "chauffeur sapi pull <checksum> --dir sapi --force"},
	"sapi schedules": {"chauffeur sapi schedules", "chauffeur sapi schedules --json"},
	"sapi schedules run": {
		"chauffeur sapi schedules run daily_reset",
	},
	"hosts add":    {"chauffeur hosts add --host api.example.com", "chauffeur hosts add --host studio.example --subdomains"},
	"hosts list":   {"chauffeur hosts list", "chauffeur hosts list --json"},
	"hosts remove": {"chauffeur hosts remove --id 4"},
	"hosts verify": {"chauffeur hosts verify --id 4"},
	"saas":         {"chauffeur saas --services notes", "chauffeur saas --services notes,board"},

	"sapi secret delete": {"chauffeur sapi secret delete shop_hook"},
	"sapi secret list":   {"chauffeur sapi secret list"},
	"sapi secret set": {
		"printf '%s' \"$SHOP_SECRET\" | chauffeur sapi secret set shop_hook",
		"chauffeur --secret-stdin sapi secret set shop_hook --from-file shop-secret.txt",
	},
	"sapi status":       {"chauffeur sapi status", "chauffeur sapi status --json"},
	"sapi test":         {"chauffeur sapi test --dir sapi", "chauffeur sapi test --dir sapi --binary ./games_sapi --plan premium"},
	"sapi usage":        {"chauffeur sapi usage", "chauffeur sapi usage --json"},
	"sapi validate":     {"chauffeur sapi validate --dir sapi", "chauffeur sapi validate --dir sapi --plan business"},
	"analytics check":   {"chauffeur analytics check --dir .", "chauffeur analytics check --dir . --schemas analytics.json --json"},
	"analytics codegen": {"chauffeur analytics codegen --lang gdscript --out scripts/analytics_events.gd", "chauffeur analytics codegen --lang ts --in analytics.json --out src/analyticsEvents.ts"},
	"analytics convert": {"chauffeur analytics convert --in items.csv --mode references --entity-type item --out items_manifest.json", "chauffeur analytics convert --in events.yaml --mode schema --flatten"},
	"analytics export": {
		"chauffeur analytics export --game <game_uid> --metrics active_players,new_players --by country --out players.csv",
		"chauffeur analytics export --game <game_uid> --from 2026-12-01 --to 2026-12-20 --format jsonl.gz --out events.jsonl.gz",
		"chauffeur analytics export --game <game_uid> --list --json",
	},
	"analytics live":           {"chauffeur analytics live --game <game_uid>", "chauffeur analytics live --game <game_uid> --event level_end --origin players --json"},
	"analytics metrics":        {"chauffeur analytics metrics", "chauffeur analytics metrics --json"},
	"analytics query":          {"chauffeur analytics query --game <game_uid> --metrics new_players,retention_day_1 --step total --by country --compare-to previous_period", "chauffeur analytics query --game <game_uid> --metrics events:level_end --filter country=DE --from 2026-12-01 --json"},
	"analytics sync":           {"chauffeur analytics sync --in items_manifest.json --game <game_uid> --dry-run", "chauffeur analytics sync --in items.csv --game <game_uid> --entity-type item"},
	"analytics funnels list":   {"chauffeur analytics funnels list --game <game_uid>", "chauffeur analytics funnels list --game <game_uid> --json"},
	"analytics funnels create": {"chauffeur analytics funnels create --game <game_uid> --name Onboarding --step session_start --step boot_ok --step level_complete:world=1 --order strict --window 86400"},
	"analytics funnels query":  {"chauffeur analytics funnels query --game <game_uid> --funnel builtin:first_session --breakdown platform", "chauffeur analytics funnels query --game <game_uid> --funnel builtin:first_session --compare-builds 1.0.0,1.1.0 --csv --out funnel.csv"},
	"analytics funnels delete": {"chauffeur analytics funnels delete fnl_abc123 --game <game_uid>"},
}

// walkCommands calls fn for the command and every visible command under it.
func walkCommands(c *cobra.Command, fn func(*cobra.Command)) {
	fn(c)
	for _, sub := range c.Commands() {
		if sub.Hidden || sub.Name() == "help" {
			continue
		}
		walkCommands(sub, fn)
	}
}

// applyExamples attaches commandExamples to the commands that have none. It is
// safe to call more than once.
func applyExamples(root *cobra.Command) {
	root.InitDefaultCompletionCmd()
	for path, lines := range commandExamples {
		cmd, _, err := root.Find(strings.Fields(path))
		if err != nil || cmd == nil || cmd == root || cmd.CommandPath() != "chauffeur "+path {
			continue
		}
		if strings.TrimSpace(cmd.Example) != "" {
			continue
		}
		cmd.Example = "  " + strings.Join(lines, "\n  ")
	}
}

// commandsMissingExamples lists the runnable leaf commands with no Example.
func commandsMissingExamples(root *cobra.Command) []string {
	var missing []string
	walkCommands(root, func(c *cobra.Command) {
		if c == root || c.HasSubCommands() || !c.Runnable() {
			return
		}
		if strings.TrimSpace(c.Example) == "" {
			missing = append(missing, strings.TrimPrefix(c.CommandPath(), "chauffeur "))
		}
	})
	sort.Strings(missing)
	return missing
}

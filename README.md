# chauffeur

`chauffeur` uploads builds, debug symbols, and store images to [Blazium Games](https://blazium.games). It is the games uploader, not [blazium-cli](https://github.com/blazium-games/blazium-cli), which installs editors.

**License:** [MIT](LICENSE)

Repository: [github.com/blazium-games/games_cli](https://github.com/blazium-games/games_cli)

## Install

### 1. npm

Linux (x64 and arm64), Windows (x64), and macOS (Intel and Apple silicon):

```text
npx @blazium-games/cli
npm install -g @blazium-games/cli
```

The command is `chauffeur`. Install `@blazium-games/cli`. License: MIT.

npm installs one of these optional binaries for the current platform:

| Package | Platform | CPU |
|---------|----------|-----|
| `@blazium-games/cli-linux-x64` | linux | x64 |
| `@blazium-games/cli-linux-arm64` | linux | arm64 |
| `@blazium-games/cli-win32-x64` | win32 | x64 |
| `@blazium-games/cli-darwin-x64` | darwin | x64 |
| `@blazium-games/cli-darwin-arm64` | darwin | arm64 |

When that optional package is installed, its binary is used and nothing is downloaded. The CDN download runs only if that package is absent.

### 2. GitHub Releases

Source and release notes:

https://github.com/blazium-games/games_cli/releases

Published binaries are the npm packages above and the CDN archives below. A checkout you build yourself uses the same file names:

| Platform | Arch | File |
|----------|------|------|
| Windows | x86_64 | `chauffeur.exe` |
| Linux | x86_64 | `chauffeur` |
| Linux | arm64 | `chauffeur` |
| macOS | arm64 | `chauffeur` |
| macOS | x86_64 | `chauffeur` |

### 3. CDN archives

The wrapper downloads these public zip archives when the optional package is missing. Each archive contains the binary and a `VERSION` file.

| Platform | Archive |
|----------|---------|
| Windows x86_64 | `https://cdn.blazium.online/tools/chauffeur/windows-amd64/latest/archive/default` |
| Linux x86_64 | `https://cdn.blazium.online/tools/chauffeur/linux-amd64/latest/archive/default` |
| Linux arm64 | `https://cdn.blazium.online/tools/chauffeur/linux-arm64/latest/archive/default` |
| macOS Apple silicon | `https://cdn.blazium.online/tools/chauffeur/darwin-arm64/latest/archive/default` |
| macOS Intel | `https://cdn.blazium.online/tools/chauffeur/darwin-amd64/latest/archive/default` |

### 4. Build from source

Requires [Go](https://go.dev/).

```text
git clone https://github.com/blazium-games/games_cli.git
cd games_cli
go test ./...
go build -o chauffeur .
```

## Personal uploads for students and contributors

Use your own contributor or class account. Use the project ID shown under **Manage upload devices** for each command. Your `addfiles.yml` must match its app, type, version, operating system and architecture. Replace `game_123` with your project ID and choose the same channel as that build.

```sh
chauffeur login --game game_123 --name "Studio laptop"
chauffeur addfiles --existing-test-build --game game_123 --asset addfiles.yml --channel dev
chauffeur logout --game game_123
```

1. Run `chauffeur login`. On [the upload approval page](https://blazium.games/account/upload-login), enter the eight-character code from your terminal. Use `--no-browser` to open the page yourself. Never enter a code sent by another person.
2. Check the project, owner and device. Approve dev, beta or both. The CLI saves the personal key automatically. No credentials need to be copied.
3. For an assigned class game, return to **Manage upload devices** after login. Select your device, review the version, platform and channel, then prepare the empty test build. Use the generated file template and replace its sample paths with your own exports. If this project has no class team, ask the owner for an existing native test build.
4. Use `addfiles --existing-test-build` with the exact same `--game` value, default service addresses and no other credentials. Unset `BLAZIUM_GAME_UID`. The saved key can upload native files only to an existing approved target. It cannot create a build, change store settings or publish to stable.
5. After uploading, `logout` erases the saved copy on that computer. To end server access, open **Manage upload devices** for the project and confirm **Revoke access** for that device. Other team members keep their own keys.

Use a separate operating system account on a shared lab computer. On Windows the login is protected with your user’s DPAPI key. On macOS and Linux the local file is readable only by its owner. Never put a key in your project, chat or version control.

## Private game source

Owners can open **Edit game > Source** on Blazium Games to create a private repository. Install Git and Git LFS. Device login also needs OpenSSH. Make sure `chauffeur` is on your PATH so Git can find its credential helper.

```sh
chauffeur auth login --game my-game
chauffeur repo request --game my-game
chauffeur repo clone --game my-game my-project
cd my-project
git lfs track "*.glb"
git add .gitattributes
git commit -m "Track 3D models with Git LFS"
git push blazium HEAD:main
```

Compare the fingerprint in your terminal with the one on the Source page before approving a device. Use `--device` if the terminal cannot open a browser. On the Source page, choose 24 hours for your own computer or 90 days for a build computer. Access for 24 hours also ends when you sign out of the browser session that approved it. Use the same game name or UID for every command. `chauffeur auth logout --game my-game` revokes Git access on this device. You can also revoke it on the site.

To attach a local project, run `chauffeur repo connect --game my-game` in its Git folder. This keeps origin, adds the blazium remote, enables LFS, and sets the local signing key and SSH commit signing. With device login, sign new commits with the approved key. For an existing unsigned history, keep the original clone intact and copy the files you want to publish into a new clone. Review what you stage and exclude secrets, caches and exports. Push main before other branches.

Use `chauffeur repo status`, `fetch`, `pull` or `push` with `--game my-game`. Pull fast-forwards from main or the branch you select with `--branch`. Push defaults to main and accepts `--branch`. Git access is separate from `chauffeur login` for personal test uploads and from build deployment credentials.

### HTTPS access without an SSH key

In **Edit game > Source**, create an automation token for one game. Choose read access for clones, pulls and LFS downloads. Choose read and write to push without SSH, or require signed commits and configure the matching signing key in your own job. Tokens have 128 characters, expire in 1 to 90 days and can be revoked on the same page.

Native Git accepts `chauffeur` as the HTTPS username and the token as the password. Use a credential manager scoped to the repository path. Keep the token out of URLs, command arguments, logs and tracked files.

For unattended jobs, inject `BLAZIUM_GIT_TOKEN` from your provider's secret store and set `GAME_UID` to the exact game UID. Skip device login. Leave the token variable unset outside these jobs. Chauffeur keeps the token out of the Git configuration and leaves existing signing options alone.

```sh
chauffeur repo head --game "$GAME_UID" --branch main --json
chauffeur repo clone --game "$GAME_UID" project
unset BLAZIUM_GIT_TOKEN
```

Schedule the head check in your own CI. Compare `commit` with the last successful build and verify the checkout matches it before running game code. A missing branch returns an empty commit. Give only a separate trusted push step a write token. Build uploads still require separate credentials. Stop any old `repo watch` processes and remove their schedules when migrating.

If the repository is busy (4295), let active Git and LFS transfers finish and wait a few seconds before retrying. If you hit the Git request limit (4290), wait a minute. With `--json`, check `retry_after_seconds` and `hint` before trying again. When Git reports only HTTP 429, Chauffeur suggests waiting a minute because it cannot tell which condition occurred.

## Distribution account

Use Chauffeur with the game owner's active developer login in `BLAZIUM_BEARER_TOKEN` on a trusted workstation. A saved upload login, project deploy key or MCP token cannot manage distribution credentials. Use the default Blazium API. First save the destination and channel in **Managed delivery** on the game page.

Run `status` to see the required identifiers and credential format for that destination. Keep the credential file outside source control, builds and shared folders. Use a private directory with a file readable only by its owner (0600 on Unix). On Windows, limit access to your account, SYSTEM and local administrators.

```sh
chauffeur delivery status google-play --game GAME_UID --channel dev
chauffeur delivery push google-play --game GAME_UID --channel dev --app-id com.example.game --credential-file /private/play.json
chauffeur delivery status google-play --game GAME_UID --channel dev
chauffeur delivery push google-play --game GAME_UID --channel dev --app-id com.example.game --credential-file /private/replacement.json --replace
chauffeur delivery remove google-play --game GAME_UID --channel dev --confirm
```

| Destination | --app-id | --account-id | --key-id | --credential-file |
| --- | --- | --- | --- | --- |
| google-play, google-play-pc, google-tv | Package name | | | Google Play service account JSON |
| app-store, mac-app-store, apple-tv, visionos | Numeric Apple ID | Issuer ID | Key ID | App Store Connect team API key (.p8) |
| microsoft-store, xbox | Product ID | Tenant ID | Client ID | Client secret |
| galaxy-store | Content ID | Service account ID | | Galaxy Store RSA API key (.pem) |
| appgallery | Numeric app ID | | | AppGallery service account JSON |
| amazon, oppo | App ID | Client ID | | Client secret |
| aptoide | Package name | | | Catappult API key |
| meta | App ID | | | App secret |
| sidequest | Package name | | | SideQuest webhook |
| altstore, sidestore, feather | Bundle ID | | | Application details only |

Use a dedicated account with the minimum permissions for this game. Never enter your personal password or a two-factor code. Use a single-line private text file for an API token, client secret or webhook. Upload only the store API credential requested here. Keep app-signing keys separate. Never use a keystore, a .p12 file or a signing certificate.

Blazium encrypts the application details and credential together. Replacing or removing them affects the entire saved record, including an existing store credential saved from the website. Changing the channel or deleting the preview also clears the record. Saving does not enable signing, contact a store or submit a build.

## Deploy key

Export the game's deploy key, then:

```bash
export BLAZIUM_ACCESS_TOKEN=...
export BLAZIUM_SECRET_KEY=...
chauffeur info
```

`chauffeur` is the terminal path for uploads. The agent path is the MCP servers. MCP can list and delete builds and images. It does not upload them.

`chauffeur events list` prints recent `bug.created`, `build.scanned` or `crash.created` events for the deploy key's game (`--event`, `--since 24h`, `--limit 50`), and `chauffeur events tail` prints new ones as they arrive, polling at the interval the server asks for (at least 10 seconds) until Ctrl+C. `--json` prints one JSON line per event, and `--cursor` resumes after a printed event. A deploy key reads only those three events for its own game; agents use the MCP events methods for the rest. Events are off until the platform turns on MCP events. See [MCP events](https://docs.blazium.games/docs/mcp/events).

## Identify the release in telemetry

Register the commit or version that the app sends in `X-Build-Id` when it cannot know the generated build UUID at compile time.

```bash
chauffeur build --asset build.yml --external-id "$GITHUB_SHA" --json
```

Use `asset.external_id` in a build or addfiles YAML file, or override it with `--external-id`. Quote the value in YAML. Use 1–64 ASCII letters, numbers, periods, hyphens, underscores or plus signs, starting with a letter or number. Keep it unique within each project, OS, architecture and channel. Include the target platform and channel when sending telemetry for a release used on multiple targets.

The server still returns a generated `build_id` for symbols and per-build reporting. Register the ID on the first build upload. When addfiles reuses an existing build it leaves that build unchanged. Run `chauffeur build` to register a missing ID. A conflicting registration for the same target fails.

## Crashes and file downloads

The deploy key that uploads builds also reads this game's crash reports, symbols and build files, so a CI job can pull them down:

```bash
chauffeur crashes test --app-id GAME_UID --build-id BUILD_UID  # sends one setup marker without files or a deploy key
chauffeur crashes pull --since 24h --dir ./crashes      # dump, log, stack trace and metadata per crash, plus index.json
chauffeur crashes usage                                # daily limits, rejected reports and suggested fixes
chauffeur crashes groups --sort count --status regressed  # see problems that came back
chauffeur crashes stack <crash-id>                      # print a symbolicated stack trace
chauffeur builds symbols pull <build-id> --dir ./symbols  # Breakpad layout for minidump_stackwalk
chauffeur builds files pull <build-id> --dir ./builds   # checked against their sha256
chauffeur media pull --dir ./store-art
```

Downloads are streamed to disk, resumed after a dropped connection, checked, and renamed into place only when complete. `--max-size` (default 2GiB) caps a file, `--force` fetches files that are already there, and `--quiet` or `--json` silence progress. A pull that fails some files exits 2 and still saves the rest. Crashes are kept for the plan's retention window. Dumps can hold memory from a player's machine; keep them private. Deploy-key headers go to the API host only, never to the storage links.

## Is the new build worse?

The deploy key also reads how the game runs for players, so a CI job can compare two builds:

```bash
chauffeur metrics compare frame_time --build-a <old-build-id> --build-b <new-build-id> --json   # read "verdict"
chauffeur metrics query frame_time --by scene           # which scene is slow
chauffeur metrics worst frame_time                      # the worst moments of the last 7 days, with their crashes
chauffeur errors --build-id <new-build-id>              # script errors
```

The verdict is `higher`, `lower`, `no_clear_change` or `not_enough_data`. `chauffeur health` shows starts and crash-free devices for each build. It needs a developer login or an API key with the `mcp:analytics.read` scope in `BLAZIUM_BEARER_TOKEN`, not a deploy key.

## Check your classes

With a current verified teacher session supplied through `BLAZIUM_USER_TOKEN`, run these commands from a shell without project credentials, game selectors or custom service URLs. Keep the token out of your command line. Replace `class_blue` with an ID from the list.

```text
chauffeur class list
chauffeur class status class_blue
chauffeur class status class_blue --json
chauffeur class pull class_blue --dir ./class
chauffeur class pull class_blue --milestone 12 --dir ./first-build
```

The list includes active classes you lead or teach. Status counts linked projects for each milestone. A late hand-in counts as submitted. An upload without a hand-in still counts as missing. The date is the scheduled class deadline. Both commands support `--json` and omit student identities and individual submissions.

`class pull` saves the newest build of every team, or the build each team handed in for one milestone, into one folder per team. It checks each file against its sha256 and keeps files that are already there. It skips web builds, which play in the browser. If a file is still being scanned or failed its scan, the command saves the rest and exits 2. Written hand-ins stay on the website. We record which files you download.

## Review a student build

Use your own student session in `BLAZIUM_USER_TOKEN`. Omit game credentials, game flags and custom service URLs. Get the class, assigned team project, milestone and uploaded build IDs from your course. The command applies to build-only milestones and native dev or beta builds.

```text
chauffeur class submit class_blue --project game_garden --milestone 6 --build build_first
```

Hand-ins may not be open yet. The command then says so and nothing is submitted.

The first command only reviews the selection. Check every ID, file checksum, deadline and replacement notice. To accept the displayed notice and hand in that exact build, run the same command again with `--confirm` followed by the review revision. Add `--accept-late` only if the review says it will be late. Repeat the review if anything changes.

Staff can review each version. The school keeps it with no end date, also after you delete your account. To have one deleted, ask your school. Handing in locks this build. Use a new build for later uploads. Follow your course rules and continue using your university's submission system unless instructed otherwise.

Keep your receipt private. With `--json`, a review returns `submitted: false`. A successful hand-in returns `submitted: true` and a receipt. If the outcome is uncertain, check with course staff before trying again.

## Commands

Every command and flag is documented in the [command reference](https://docs.blazium.games/docs/cli/reference). `chauffeur <command> --help` prints the same text, and `chauffeur gendocs --dir <folder>` writes it as Markdown from your binary.

| Group | Commands | Reference |
|-------|----------|-----------|
| Builds and files | `build`, `addfiles`, `genbuild`, `addchangelog`, `setfiles` | [builds-and-files](https://docs.blazium.games/docs/cli/reference/builds-and-files) |
| Symbols | `symbols` | [symbols](https://docs.blazium.games/docs/cli/reference/symbols) |
| Store images | `media list`, `cover`, `thumbnail`, `add`, `delete`, `move`, `order`, `pull` | [media](https://docs.blazium.games/docs/cli/reference/media) |
| Game info | `info`, `builds list`, `builds files`, `builds files pull`, `builds symbols`, `builds symbols pull` | [game-info](https://docs.blazium.games/docs/cli/reference/game-info) |
| Crashes | `crashes`, `crashes test`, `crashes overview`, `setup`, `usage`, `groups`, `installs`, `sessions`, `get`, `stack`, `dump`, `log`, `pull` | [crashes](https://docs.blazium.games/docs/cli/reference/crashes) |
| Health and performance | `health`, `errors`, `metrics`, `metrics query`, `metrics compare`, `metrics worst` | [health-and-performance](https://docs.blazium.games/docs/cli/reference/health-and-performance) |
| Bugs and events | `bugs`, `bugs screenshot`, `bugs log`, `bugs pull` (`--with-crash`), `events list`, `events tail` | [bugs-and-events](https://docs.blazium.games/docs/cli/reference/bugs-and-events) |
| Scripted lobbies | `lobby publish`, `list`, `status`, `set`, `analytics`, `audit` | [lobby](https://docs.blazium.games/docs/cli/reference/lobby) |
| Lobby data | `lobby data`, `lobby config`, `lobby secret`, `lobby usage` | [lobby-data](https://docs.blazium.games/docs/cli/reference/lobby-data) |
| Scripted API | `sapi init`, `validate`, `test`, `dev`, `publish`, `pull`, `status`, `packs`, `activate`, `logs`, `usage`, `analytics`, `audit`, `schedules`, `logic add`, `logics`, `call` | [scripted-api](https://docs.blazium.games/docs/cli/reference/scripted-api) |
| Scripted API data | `sapi data` | [scripted-api-data](https://docs.blazium.games/docs/cli/reference/scripted-api-data) |
| Scripted API config and secrets | `sapi config`, `sapi secret` | [scripted-api-config-and-secrets](https://docs.blazium.games/docs/cli/reference/scripted-api-config-and-secrets) |
| Scripted API features | `sapi features`, `sapi feature` | [scripted-api-features](https://docs.blazium.games/docs/cli/reference/scripted-api-features) |
| Progress | `progress show`, `progress apply` (needs a developer login, not a deploy key) | [progress](https://docs.blazium.games/docs/cli/reference/progress) |
| Analytics | `analytics query`, `analytics export`, `analytics metrics`, `analytics live`, `analytics check`, `analytics codegen`, `analytics convert`, `analytics sync` | [analytics](https://docs.blazium.games/docs/cli/reference/analytics) |
| Items | `items` | [items](https://docs.blazium.games/docs/cli/reference/items) |
| Mint keys | `mint-key` | [mint-key](https://docs.blazium.games/docs/cli/reference/mint-key) |
| Blog | `blog`, `blog show` | [blog](https://docs.blazium.games/docs/cli/reference/blog) |
| Patrons | `patron` | [patron](https://docs.blazium.games/docs/cli/reference/patron) |
| Shell completion and docs | `completion`, `gendocs` | [completion-and-gendocs](https://docs.blazium.games/docs/cli/reference/completion-and-gendocs) |

A test (`help_test.go`) fails when a command has no description, a flag has no usage text, or a command has no example. The docs repository runs a second check that every command and flag appears in the reference.

Skills that use this tool:

- `blazium-games-deploy` ships builds and symbols
- `blazium-games-crash-reporting` pulls crashes, dumps and symbols
- `blazium-games-store-page` edits the listing
- `blazium-games-keys` rotates the deploy key

## Client connections

<!-- generated from games_docs/connectors.json -->
[Blazium Games connectors](https://docs.blazium.games/docs/connectors) use separate developer and player endpoints. Select the permissions you need when signing in. Keep keys out of configuration files.

| Hosted MCP | Client setup |
| --- | --- |
| OAuth documented | [Claude Code](https://docs.blazium.games/docs/connectors#claude), [Claude, Desktop and Cowork](https://docs.blazium.games/docs/connectors#claude-app), [ChatGPT](https://docs.blazium.games/docs/connectors#chatgpt), [Codex CLI](https://docs.blazium.games/docs/connectors#codex), [Cursor](https://docs.blazium.games/docs/connectors#cursor), [VS Code with Copilot](https://docs.blazium.games/docs/connectors#vscode), [GitHub Copilot CLI](https://docs.blazium.games/docs/connectors#copilot), [Grok Build](https://docs.blazium.games/docs/connectors#grok), [Grok chat](https://docs.blazium.games/docs/connectors#grok-chat), [Antigravity](https://docs.blazium.games/docs/connectors#antigravity), [OpenCode V2](https://docs.blazium.games/docs/connectors#opencode), [OpenCode V1](https://docs.blazium.games/docs/connectors#opencode-v1), [Devin Desktop and CLI](https://docs.blazium.games/docs/connectors#devin), [Goose](https://docs.blazium.games/docs/connectors#goose), [Cline CLI](https://docs.blazium.games/docs/connectors#cline), [Kiro](https://docs.blazium.games/docs/connectors#kiro), [Hermes Agent](https://docs.blazium.games/docs/connectors#hermes), [Gemini CLI](https://docs.blazium.games/docs/connectors#gemini), [Zed](https://docs.blazium.games/docs/connectors#zed), [Amp](https://docs.blazium.games/docs/connectors#amp) |
| Check version or workspace | [Devin Cloud](https://docs.blazium.games/docs/connectors#devin-cloud), [OpenClaw](https://docs.blazium.games/docs/connectors#openclaw), [Roo Code](https://docs.blazium.games/docs/connectors#roo) |
| Key only | [Copilot cloud agent and code review](https://docs.blazium.games/docs/connectors#copilot-cloud) |
| Unverified | [Muse](https://docs.blazium.games/docs/connectors#muse) |
| No native MCP | [Aider](https://docs.blazium.games/docs/connectors#aider) |

To inspect a scene in a local project, use the [editor connector](https://blazium.app/connectors).
<!-- end generated connectors -->

## Platform

- Docs: [docs.blazium.games](https://docs.blazium.games) and the map [llms.txt](https://docs.blazium.games/llms.txt)
- Skills: `npm install @blazium-games/skills`, or Cursor Settings > Plugins > `blazium-games/games_skill`. Index: [SKILL_TREE.md](https://github.com/blazium-games/games_skill/blob/master/SKILL_TREE.md)
- MCP: [developer server](https://docs.blazium.games/docs/mcp) at `https://mcp.blazium.games/developer` (`/mcp` still reaches it), and [player server](https://docs.blazium.games/docs/mcp/player) at `https://mcp.blazium.games/player`
- CLI: `npm install -g @blazium-games/cli` (`chauffeur`), guide at [docs.blazium.games/docs/cli](https://docs.blazium.games/docs/cli)
- Launcher: BlaziumLauncher at `{autopf}\Blazium\Games` on Windows. Shared tools are in `{autopf}\Blazium`. Setup from [Releases](https://github.com/blazium-games/games_launcher/releases), guide at [desktop app](https://docs.blazium.games/docs/storefront/desktop-app)
- Support: [blazium-games/support](https://github.com/blazium-games/support/issues). Status: [status.blazium.games](https://status.blazium.games)

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

type ciTarget struct {
	OS            string `yaml:"os"`
	Arch          string `yaml:"arch"`
	Image         string `yaml:"image,omitempty"`
	WebEngine     string `yaml:"web_engine,omitempty"`
	WebVersion    string `yaml:"web_version,omitempty"`
	WebVariant    string `yaml:"web_variant,omitempty"`
	WebPack       string `yaml:"web_pack,omitempty"`
	ExportTargets string `yaml:"export_targets,omitempty"`
}

func (t ciTarget) platform() PlatformSpec {
	return PlatformSpec{OS: t.OS, Arch: t.Arch, Channel: "dev"}
}
func (t ciTarget) name() string { return t.OS + "/" + t.Arch }

type ciPipeline struct {
	GameID  string     `yaml:"game_id"`
	Image   string     `yaml:"image"`
	Targets []ciTarget `yaml:"targets"`
}

var ciImage = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
var ciCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
var ciGeneration = regexp.MustCompile(`^[0-9a-f]{32}$`)

func readPipeline(path, gameID string) (ciPipeline, error) {
	var p ciPipeline
	f, err := os.Open(path)
	if err != nil {
		return p, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil {
		return p, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if len(raw) > 65536 || dec.Decode(&p) != nil || dec.Decode(new(any)) != io.EOF {
		return p, usageErrorf("use one pipeline YAML document up to 64 KiB with game_id, image and targets")
	}
	if p.GameID != gameID || !validUID(p.GameID) {
		return p, usageErrorf("pipeline game_id must be the approved game UID %s", gameID)
	}
	if len(p.Targets) < 1 || len(p.Targets) > 32 {
		return p, usageErrorf("list 1 to 32 targets in the pipeline")
	}
	seen := map[string]bool{}
	for i := range p.Targets {
		t := &p.Targets[i]
		platform, err := validatePlatform(t.OS, t.Arch, "dev")
		if err != nil {
			return p, err
		}
		t.OS, t.Arch = platform.OS, platform.Arch
		if seen[t.name()] {
			return p, usageErrorf("duplicate pipeline target %s", t.name())
		}
		seen[t.name()] = true
		if t.Image == "" {
			t.Image = p.Image
		}
		if !ciImage.MatchString(t.Image) {
			return p, usageErrorf("%s needs a local Docker image ID starting with sha256:", t.name())
		}
		if err := validateWebPackFields(t.OS, t.WebPack, t.ExportTargets); err != nil {
			return p, err
		}
		if t.OS != "web" && (t.WebEngine != "" || t.WebVersion != "" || t.WebVariant != "") {
			return p, usageErrorf("web fields are only for web targets")
		}
		if err := requireWebPack(t.OS, t.WebEngine, t.WebVersion, t.WebVariant); err != nil {
			return p, err
		}
	}
	return p, nil
}

type ciRun struct {
	Game       string        `json:"game_id"`
	Generation string        `json:"generation"`
	Commit     string        `json:"commit"`
	Version    string        `json:"version"`
	State      string        `json:"state"`
	Builds     []buildResult `json:"builds"`
}

// An owner controls the runner policy outside the checked-out source. A new
// repository generation or a different matrix must never reuse an old build.
func newCIRun(p ciPipeline, generation, commit string) ciRun {
	config, _ := json.Marshal(p)
	digest := sha256.Sum256(append(config, generation+commit...))
	return ciRun{Game: p.GameID, Generation: generation, Commit: commit, Version: fmt.Sprintf("ci-%x", digest[:14])}
}

type ciRunner struct {
	pipeline   ciPipeline
	dir        string
	generation string
	paused     string
	client     *Client
	head       func(context.Context) (string, error)
	status     func(context.Context) (string, error)
	snapshot   func(context.Context, string, string) error
	build      func(context.Context, string, string, ciTarget, *Client) (buildFileUpload, error)
}

var errCISuperseded = errors.New("main changed during the run. Check the latest push")

func (r *ciRunner) current(ctx context.Context, commit string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	gen, err := r.status(ctx)
	if err != nil {
		return err
	}
	if gen != r.generation {
		return errors.New("the repository changed. Review the new repository and restart the runner")
	}
	tip, err := r.head(ctx)
	if err != nil {
		return err
	}
	if tip != commit {
		return errCISuperseded
	}
	return nil
}

func (r *ciRunner) run(ctx context.Context) (ciRun, error) {
	tip, err := r.head(ctx)
	if err != nil {
		return ciRun{}, err
	}
	if tip == "" {
		return ciRun{Game: r.pipeline.GameID, State: "waiting"}, nil
	}
	if !ciCommit.MatchString(tip) {
		return ciRun{}, errors.New("invalid main commit")
	}
	run := newCIRun(r.pipeline, r.generation, tip)
	if tip == r.paused {
		run.State = "paused"
		return run, nil
	}
	r.paused = ""
	checkpoint := "watch-" + run.Game + ".json"
	if r.client == nil {
		checkpoint = "check-" + checkpoint
	}
	prev, err := loginReadPrivateFile(filepath.Join(r.dir, checkpoint))
	if err == nil {
		var saved ciRun
		if json.Unmarshal(prev, &saved) != nil {
			return run, errors.New("cannot read the last pipeline receipt")
		}
		if saved.Version == run.Version && saved.Game == run.Game && saved.Commit == tip && saved.Generation == run.Generation {
			saved.State = "unchanged"
			return saved, nil
		}
	} else if !os.IsNotExist(err) {
		return run, err
	}
	if err := r.current(ctx, tip); err != nil {
		return run, err
	}
	if r.client != nil {
		if err := ciDestination(r.client, run.Game); err != nil {
			return run, err
		}
	}
	work, err := os.MkdirTemp("", "chauffeur-ci-*")
	if err != nil {
		return run, err
	}
	defer os.RemoveAll(work)
	logf("Preparing main at %.12s for %d target(s).\n", tip, len(r.pipeline.Targets))
	if err := r.snapshot(ctx, work, tip); err != nil {
		return run, err
	}
	var uploads []buildFileUpload
	var outputBytes int64
	for _, target := range r.pipeline.Targets {
		logf("Building %s...\n", target.name())
		u, err := r.build(ctx, work, tip, target, r.client)
		if err != nil {
			return run, fmt.Errorf("%s: %w", target.name(), err)
		}
		outputBytes += u.Size
		if outputBytes > maxBuildFileBytes {
			return run, errors.New("combined target archives exceed 5 GiB")
		}
		uploads = append(uploads, u)
		run.Builds = append(run.Builds, buildResult{OS: target.OS, Arch: target.Arch, Channel: "dev", Checksum: u.Checksum})
	}
	run.State = "built"
	if r.client != nil {
		if err := ciDestination(r.client, run.Game); err != nil {
			return run, err
		}
		for i, u := range uploads {
			if err := r.current(ctx, tip); err != nil {
				return run, err
			}
			label := r.pipeline.Targets[i].name()
			logf("Staging %s on dev and waiting for the scan...\n", label)
			result, err := ciStage(r.client, run, u)
			if err != nil {
				return run, fmt.Errorf("%s: %w", label, err)
			}
			run.Builds[i] = result
		}
		if err := r.current(ctx, tip); err != nil {
			return run, err
		}
		run.State = "staged"
	}
	data, err := json.Marshal(run)
	if err != nil {
		return run, err
	}
	return run, loginWriteAtomic(r.dir, checkpoint, data)
}

func (r *ciRunner) watch(ctx context.Context, once bool) error {
	// Only one local publisher per game, including concurrent scheduled invocations.
	unlock, err := ciLock(filepath.Join(r.dir, "watch-"+r.pipeline.GameID+".lock"))
	if err != nil {
		return err
	}
	defer unlock()
	var failed string
	var retries int
	for {
		run, err := r.run(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if once {
			if err != nil {
				return err
			}
			if jsonOutput {
				return emit(run)
			}
			for _, b := range run.Builds {
				logf("%s/%s SHA-256 %s\n", b.OS, b.Arch, b.Checksum)
				if b.BuildID != "" {
					logf("  Dev build %s, clean file %s\n", b.BuildID, b.FileUID)
				}
			}
			if run.State == "waiting" {
				logln("Waiting for the first push to main.")
			} else {
				logf("%s %s at %.12s.\n", run.Version, run.State, run.Commit)
			}
			return nil
		}
		wait := time.Minute
		if err != nil {
			var ae *apiError
			if errors.As(err, &ae) && (ae.Status == http.StatusUnauthorized || ae.Status == http.StatusForbidden) {
				return err
			}
			if errors.Is(err, errCISuperseded) {
				wait = 3 * time.Second
			} else if errors.As(err, &ae) && ae.RetryAfterSeconds > 0 {
				wait = time.Duration(ae.RetryAfterSeconds) * time.Second
			} else {
				if failed != run.Commit {
					failed = run.Commit
					retries = 0
				}
				retries++
				if retries >= 3 {
					if run.Commit == "" {
						return fmt.Errorf("could not read main after three attempts: %w", err)
					}
					r.paused = run.Commit
					logf("Paused %.12s after three failures. Push a fix to main or restart to retry this commit.\n", run.Commit)
				}
				wait *= time.Duration(retries)
			}
			logf("Pipeline paused for %s. %s\n", wait, termSafe(err.Error()))
		} else {
			retries = 0
			if run.State == "built" || run.State == "staged" {
				logf("%s %s for %.12s.\n", run.Version, run.State, run.Commit)
			}
		}
		if err := sleepContext(ctx, wait); err != nil {
			return err
		}
	}
}

func watchCommand(cmd *cobra.Command, game, dir string, p gitProfile) error {
	path, _ := cmd.Flags().GetString("pipeline")
	once, _ := cmd.Flags().GetBool("once")
	deploy, _ := cmd.Flags().GetBool("deploy")
	if jsonOutput && !once {
		return usageErrorf("use --once with --json for one pipeline result")
	}
	if path == "" {
		return usageErrorf("pass --pipeline with your trusted runner YAML file")
	}
	policy, err := readPipeline(path, p.GameID)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Restore the default handler after the first interrupt so the operator
	// can still stop a slow in-flight upload.
	go func() { <-ctx.Done(); stop() }()
	repo := ciRepository{game: game, profile: p}
	generation, err := repo.generation(ctx)
	if err != nil {
		return err
	}
	r := ciRunner{pipeline: policy, dir: dir, generation: generation, head: repo.head, status: repo.generation, snapshot: repo.snapshot, build: ciBuild}
	if deploy {
		if strings.TrimSpace(os.Getenv("BLAZIUM_BEARER_TOKEN")) != "" {
			return usageErrorf("use a deploy key for this game and unset BLAZIUM_BEARER_TOKEN")
		}
		r.client, err = deployClient(cmd)
		if err != nil {
			return err
		}
		if r.client.bearerToken != "" {
			return usageErrorf("use a per-game deploy key for automated staging")
		}
	} else {
		logln("Build only. Add --deploy to stage clean builds on dev.")
	}
	if !once {
		logln("Watching main once a minute. Press Ctrl+C to stop.")
	}
	return r.watch(ctx, once)
}

package main

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

type releaseWorkflow struct {
	Jobs map[string]struct {
		Outputs map[string]string `yaml:"outputs"`
		Steps   []struct {
			ID              string            `yaml:"id"`
			Name            string            `yaml:"name"`
			If              string            `yaml:"if"`
			ContinueOnError bool              `yaml:"continue-on-error"`
			Env             map[string]string `yaml:"env"`
			Run             string            `yaml:"run"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

// Offline regression for .github/workflows/release.yml: verifies that plan
// records the run attempt in which check-spec passed, and that the npm job's
// tag-and-publish script allows first runs, full reruns, tagged resumes, and
// explicit allow-stale-spec retries while blocking untagged failed-job retries
// and preserving tag/npm integrity checks.
func TestReleaseWorkflowSpecCheckRetryGate(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf releaseWorkflow
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatalf("parse release.yml: %v", err)
	}

	plan := wf.Jobs["plan"]
	if got := plan.Outputs["spec-checked-attempt"]; got != "${{ steps.spec-check.outputs.attempt }}" {
		t.Fatalf("plan.outputs.spec-checked-attempt = %q", got)
	}
	checkSpecIdx, recordIdx := -1, -1
	var recordRun string
	for i, s := range plan.Steps {
		if strings.Contains(s.Run, "go run ./cmd/check-spec") {
			checkSpecIdx = i
			if s.ContinueOnError {
				t.Fatalf("check-spec step must not set continue-on-error")
			}
		}
		if s.ID == "spec-check" {
			recordIdx = i
			recordRun = s.Run
			if s.ContinueOnError {
				t.Fatalf("spec-check record step must not set continue-on-error")
			}
			if cond := strings.TrimSpace(s.If); cond != "" && cond != "success()" {
				t.Fatalf("spec-check record step must only run on default success(), got if: %q", s.If)
			}
		}
	}
	if checkSpecIdx < 0 || recordIdx <= checkSpecIdx {
		t.Fatalf("spec-check record step (idx %d) must run strictly after check-spec step (idx %d)", recordIdx, checkSpecIdx)
	}

	var npmScript string
	var npmEnv map[string]string
	for _, s := range wf.Jobs["npm"].Steps {
		if strings.HasPrefix(s.Name, "Tag v") {
			npmScript = s.Run
			npmEnv = s.Env
			break
		}
	}
	if npmScript == "" {
		t.Fatal("Tag and publish step not found in release.yml")
	}
	if npmEnv["SPEC_CHECKED_ATTEMPT"] != "${{ needs.plan.outputs.spec-checked-attempt }}" ||
		npmEnv["ALLOW_STALE"] != "${{ inputs.allow-stale-spec }}" {
		t.Fatalf("npm step env = %v; want SPEC_CHECKED_ATTEMPT and ALLOW_STALE wired", npmEnv)
	}

	if runtime.GOOS == "windows" {
		t.Skip("POSIX bash simulation of release.yml npm step")
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not found")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not found")
	}

	const (
		version = "1.3.0"
		sha     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		other   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)

	makeTarball := func(t *testing.T, path, pkgName string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		body := []byte(`{"name":"` + pkgName + `","version":"` + version + `"}`)
		if err := tw.WriteHeader(&tar.Header{Name: "package/package.json", Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
	}

	cases := map[string]struct {
		planAttempt string
		runAttempt  string
		allowStale  string
		taggedSHA   string
		npmExists   string // comma-separated package names already on npm
		wantOK      bool
		wantTagged  bool
		wantPub     int
		wantErr     string
	}{
		"first run untagged": {
			planAttempt: "1", runAttempt: "1", allowStale: "false",
			wantOK: true, wantTagged: true, wantPub: 3,
		},
		"rerun failed jobs untagged blocked": {
			planAttempt: "1", runAttempt: "2", allowStale: "false",
			wantOK: false, wantTagged: false, wantPub: 0, wantErr: "Re-run all jobs",
		},
		"rerun all jobs untagged allowed": {
			planAttempt: "2", runAttempt: "2", allowStale: "false",
			wantOK: true, wantTagged: true, wantPub: 3,
		},
		"tagged resume on failed-jobs retry": {
			planAttempt: "1", runAttempt: "2", allowStale: "false",
			taggedSHA: sha, npmExists: "@meshy-ai/cli-linux-x64",
			wantOK: true, wantTagged: false, wantPub: 2,
		},
		"explicit allow-stale on untagged retry": {
			planAttempt: "1", runAttempt: "2", allowStale: "true",
			wantOK: true, wantTagged: true, wantPub: 3,
		},
		"integrity: tag points to another commit": {
			planAttempt: "1", runAttempt: "1", allowStale: "false",
			taggedSHA: other,
			wantOK:    false, wantTagged: false, wantPub: 0, wantErr: "already tags " + other,
		},
		"integrity: untagged but already on npm": {
			planAttempt: "1", runAttempt: "1", allowStale: "false",
			npmExists: "meshy-cli",
			wantOK:    false, wantTagged: false, wantPub: 0, wantErr: "already on npm but v" + version + " does not exist",
		},
		"empty plan attempt output blocked": {
			planAttempt: "", runAttempt: "1", allowStale: "false",
			wantOK: false, wantTagged: false, wantPub: 0, wantErr: "Re-run all jobs",
		},
	}

	// Execute the real Record spec check attempt step to produce the output
	// that feeds SPEC_CHECKED_ATTEMPT (rather than relying on literal matching).
	runRecordStep := func(t *testing.T, attempt string) string {
		t.Helper()
		if attempt == "" {
			return ""
		}
		outFile := filepath.Join(t.TempDir(), "github_output")
		cmd := exec.Command("bash", "-euo", "pipefail", "-c", recordRun)
		cmd.Env = append(os.Environ(), "GITHUB_RUN_ATTEMPT="+attempt, "GITHUB_OUTPUT="+outFile)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("record step failed for attempt %s: %v\n%s", attempt, err, out)
		}
		rawOut, err := os.ReadFile(outFile)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(rawOut)), "\n") {
			if val, ok := strings.CutPrefix(line, "attempt="); ok {
				return val
			}
		}
		t.Fatalf("record step wrote no attempt= line: %q", string(rawOut))
		return ""
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			work := t.TempDir()
			binDir := filepath.Join(work, "bin")
			if err := os.MkdirAll(binDir, 0o755); err != nil {
				t.Fatal(err)
			}
			logFile := filepath.Join(work, "actions.log")

			makeTarball(t, filepath.Join(work, "packages", "tarballs", "platforms", "linux-x64.tgz"), "@meshy-ai/cli-linux-x64")
			makeTarball(t, filepath.Join(work, "packages", "tarballs", "meshy-cli-"+version+".tgz"), "meshy-cli")
			makeTarball(t, filepath.Join(work, "packages", "tarballs", "meshy-ai-cli-"+version+".tgz"), "@meshy-ai/cli")

			ghStub := `#!/usr/bin/env bash
if [ "$1" = "api" ] && [ "$2" = "-X" ] && [ "$3" = "POST" ]; then
  echo "TAGGED $*" >> "$STUB_LOG"
  exit 0
fi
if [ "$1" = "api" ] && [[ "$2" == repos/*/commits/* ]]; then
  if [ -n "$STUB_TAGGED_SHA" ]; then
    echo "$STUB_TAGGED_SHA"
    exit 0
  fi
  exit 1
fi
exit 1
`
			npmStub := `#!/usr/bin/env bash
if [ "$1" = "view" ]; then
  pkg="${2%@*}"
  if [[ ",$STUB_NPM_EXISTS," == *",$pkg,"* ]]; then
    echo "\"$VERSION\""
    exit 0
  fi
  echo '{"error":{"code":"E404"}}'
  exit 1
fi
if [ "$1" = "publish" ]; then
  echo "PUBLISH $2" >> "$STUB_LOG"
  exit 0
fi
exit 1
`
			if err := os.WriteFile(filepath.Join(binDir, "gh"), []byte(ghStub), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(binDir, "npm"), []byte(npmStub), 0o755); err != nil {
				t.Fatal(err)
			}

			recordedAttempt := runRecordStep(t, tc.planAttempt)
			cmd := exec.Command("bash", "-euo", "pipefail", "-c", npmScript)
			cmd.Dir = work
			cmd.Env = append(os.Environ(),
				"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"GITHUB_REPOSITORY=meshy-dev/meshy-cli",
				"GITHUB_SHA="+sha,
				"GITHUB_RUN_ATTEMPT="+tc.runAttempt,
				"VERSION="+version,
				"DIST_TAG=latest",
				"ALLOW_STALE="+tc.allowStale,
				"SPEC_CHECKED_ATTEMPT="+recordedAttempt,
				"STUB_TAGGED_SHA="+tc.taggedSHA,
				"STUB_NPM_EXISTS="+tc.npmExists,
				"STUB_LOG="+logFile,
			)
			out, runErr := cmd.CombinedOutput()
			if tc.wantOK && runErr != nil {
				t.Fatalf("expected success, got %v\n%s", runErr, out)
			}
			if !tc.wantOK {
				if runErr == nil {
					t.Fatalf("expected failure containing %q, succeeded:\n%s", tc.wantErr, out)
				}
				if tc.wantErr != "" && !strings.Contains(string(out), tc.wantErr) {
					t.Fatalf("output %q lacks %q", string(out), tc.wantErr)
				}
			}
			logBytes, _ := os.ReadFile(logFile)
			logText := string(logBytes)
			if gotTagged := strings.Contains(logText, "TAGGED "); gotTagged != tc.wantTagged {
				t.Errorf("tagged=%v, want %v (log=%q)", gotTagged, tc.wantTagged, logText)
			}
			if gotPub := strings.Count(logText, "PUBLISH "); gotPub != tc.wantPub {
				t.Errorf("published=%d, want %d (log=%q)", gotPub, tc.wantPub, logText)
			}
		})
	}
}

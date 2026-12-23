package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Limits on a validation.
const (
	validateLimit = 2 * time.Minute
	maxOutput     = 4 << 20
	maxProblems   = 500
)

// problem is one error or warning of `terraform validate`.
type problem struct {
	Error   bool
	Summary string
	Detail  string
	File    string // absolute; "" when the problem has no place
	Line    int
}

// validate runs `<program> validate -json` in dir. It checks the
// configuration only: no backend, no state, no cloud API. It does start the
// providers init installed, to ask them for their schemas, so Flint's sandbox
// (no network, no home folder) holds for them too.
func validate(ctx context.Context, program, dir string) ([]problem, error) {
	ctx, cancel := context.WithTimeout(ctx, validateLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, "validate", "-json", "-no-color")
	cmd.Dir = dir
	// The user's CLI configuration may hold registry tokens and isn't needed
	// to check a configuration that is already initialized.
	cmd.Env = append(os.Environ(), "TF_CLI_CONFIG_FILE="+os.DevNull, "CHECKPOINT_DISABLE=1", "TF_IN_AUTOMATION=1", "TF_INPUT=0")
	stdout, stderr := &limited{max: maxOutput}, &limited{max: 64 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	err := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("%s validate took longer than %s", program, validateLimit)
	}
	if errors.Is(err, fs.ErrPermission) {
		return nil, fmt.Errorf("Flint's sandbox doesn't let the extension run %s, which happens when it is a link to a folder that isn't on your PATH; Validate in Terminal works", program)
	}
	// With problems it exits with status 1 and still prints its report.
	problems, parseErr := parseReport(stdout.Bytes(), dir)
	if parseErr == nil {
		return problems, nil
	}
	if text := strings.TrimSpace(stderr.String()); text != "" {
		return nil, errors.New(firstLines(text, 3))
	}
	return nil, cmp.Or(err, parseErr)
}

// parseReport reads validate's JSON report; places become absolute paths.
func parseReport(data []byte, dir string) ([]problem, error) {
	var r struct {
		Valid       *bool `json:"valid"`
		Diagnostics []struct {
			Severity string `json:"severity"`
			Summary  string `json:"summary"`
			Detail   string `json:"detail"`
			Range    *struct {
				Filename string `json:"filename"`
				Start    struct {
					Line int `json:"line"`
				} `json:"start"`
			} `json:"range"`
		} `json:"diagnostics"`
	}
	if err := json.Unmarshal(data, &r); err != nil || r.Valid == nil {
		return nil, errors.New("its answer is not a validation report")
	}
	out := []problem{}
	for _, d := range r.Diagnostics {
		if len(out) == maxProblems {
			break
		}
		p := problem{Error: d.Severity == "error", Summary: d.Summary, Detail: d.Detail}
		if d.Range != nil && d.Range.Filename != "" {
			p.File, p.Line = d.Range.Filename, d.Range.Start.Line
			if !filepath.IsAbs(p.File) {
				p.File = filepath.Join(dir, filepath.FromSlash(p.File))
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// needsInit: the report says that init has to run first.
func needsInit(ps []problem) bool {
	for _, p := range ps {
		if strings.Contains(p.Detail, "terraform init") || strings.Contains(p.Detail, "tofu init") {
			return true
		}
	}
	return false
}

func firstLines(s string, n int) string {
	lines := strings.SplitN(s, "\n", n+1)
	return strings.Join(lines[:min(n, len(lines))], " ")
}

// limited keeps the first max bytes written to it.
type limited struct {
	bytes.Buffer
	max int
}

func (l *limited) Write(p []byte) (int, error) {
	if room := l.max - l.Len(); room > 0 {
		_, _ = l.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

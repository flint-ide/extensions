package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// project is what the panel shows: a project of an organization on a Sentry
// server. The token is in the system keyring only (secrets/*).
type project struct {
	URL          string `json:"url"` // without a slash at the end
	Organization string `json:"organization"`
	Project      string `json:"project"`
}

const defaultURL = "https://sentry.io"

var slugPattern = regexp.MustCompile(`^[a-z0-9_][a-z0-9_-]{0,99}$`)

// check reports what is wrong with a project, by form field.
func (p project) check() map[string]string {
	bad := map[string]string{}
	u, err := url.Parse(p.URL)
	switch {
	case err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && u.Scheme != "http":
		bad["url"] = "is not an address such as https://sentry.io"
	case u.Scheme == "http" && !loopback(u.Hostname()):
		bad["url"] = "must start with https://, or the token would be sent unencrypted"
	}
	for field, slug := range map[string]string{"organization": p.Organization, "project": p.Project} {
		if !slugPattern.MatchString(slug) {
			bad[field] = "is the short name in Sentry's addresses: small letters, digits, dashes and underscores"
		}
	}
	return bad
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// secretKey names the token in the keyring. It is made from the server's
// address, so a token is only ever sent to the server it was entered for.
func (p project) secretKey() string {
	sum := sha256.Sum256([]byte(p.URL))
	return "token." + hex.EncodeToString(sum[:12])
}

func (p project) name() string { return p.Organization + "/" + p.Project }

// issueURL is the issue's page. It is built here, not taken from the answer.
func (p project) issueURL(id string) string {
	return fmt.Sprintf("%s/organizations/%s/issues/%s/", p.URL, p.Organization, id)
}

// store is the file with the project, in the extension's data folder.
type store struct{ path string }

// load is nil when no project is connected.
func (s store) load() (*project, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p project
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("%s: %w", s.path, err)
	}
	if len(p.check()) > 0 { // edited by hand
		return nil, fmt.Errorf("%s doesn't name a project", s.path)
	}
	return &p, nil
}

func (s store) save(p project) error {
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), "project-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }() // gone already once it is renamed
	_, err = f.Write(append(data, '\n'))
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.path)
}

func (s store) remove() error {
	if err := os.Remove(s.path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// cleanURL takes the slash off the end of what the user typed.
func cleanURL(s string) string { return strings.TrimRight(strings.TrimSpace(s), "/") }

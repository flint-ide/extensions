package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/flint-ide/extensions/redis/internal/redis"
)

// connection is a saved server. The password is in the system keyring only
// (secrets/*); HasPassword says that there is one, so a server without a
// password never needs the keyring.
type connection struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Host        string `json:"host"`
	Port        int    `json:"port"`
	DB          int    `json:"db"`
	User        string `json:"user,omitempty"`
	TLS         bool   `json:"tls,omitempty"`
	AllowWrites bool   `json:"allowWrites,omitempty"`
	HasPassword bool   `json:"hasPassword,omitempty"`
}

const maxConnections = 50

var (
	idPattern   = regexp.MustCompile(`^[a-z0-9]{1,40}$`)
	hostPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,252}[A-Za-z0-9])?$`)
)

// check reports what is wrong with a connection, by form field.
func (c connection) check() map[string]string {
	bad := map[string]string{}
	if strings.TrimSpace(c.Name) == "" || len(c.Name) > 60 || strings.ContainsFunc(c.Name, unicode.IsControl) {
		bad["name"] = "needs 1 to 60 characters"
	}
	if !hostPattern.MatchString(c.Host) && net.ParseIP(c.Host) == nil {
		bad["host"] = "is not a host name or IP address (the port has its own field)"
	}
	if c.Port < 1 || c.Port > 65535 {
		bad["port"] = "must be 1 to 65535"
	}
	if c.DB < 0 || c.DB > maxDB {
		bad["db"] = fmt.Sprintf("must be 0 to %d", maxDB)
	}
	if len(c.User) > 256 {
		bad["user"] = "is too long"
	}
	return bad
}

const maxDB = 65535

func (c connection) secretKey() string { return "password." + c.ID }

func (c connection) options(password string) redis.Options {
	return redis.Options{Host: c.Host, Port: c.Port, DB: c.DB, User: c.User, Password: password, TLS: c.TLS, AllowWrites: c.AllowWrites}
}

// address is "localhost:6379 · db 0".
func (c connection) address() string {
	return fmt.Sprintf("%s · db %d", c.options("").Address(), c.DB)
}

// inTheClear: a password travels unencrypted to another machine.
func (c connection) inTheClear() bool {
	ip := net.ParseIP(c.Host)
	return c.HasPassword && !c.TLS && c.Host != "localhost" && (ip == nil || !ip.IsLoopback())
}

// store is the file with the connections, in the extension's data folder.
type store struct{ path string }

func (s store) load() ([]connection, error) {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []connection
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, fmt.Errorf("%s: %w", s.path, err)
	}
	// The file could have been edited by hand.
	return slices.DeleteFunc(all, func(c connection) bool { return !idPattern.MatchString(c.ID) || len(c.check()) > 0 }), nil
}

func (s store) save(all []connection) error {
	data, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), "connections-*")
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

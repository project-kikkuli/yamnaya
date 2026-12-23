package core

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

const ownerHostSchema = `
CREATE TABLE IF NOT EXISTS ym_owner_host (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	host TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS ym_host_versions (
	host TEXT PRIMARY KEY,
	version TEXT NOT NULL DEFAULT '',
	seen INTEGER NOT NULL DEFAULT 0,
	pushed INTEGER NOT NULL DEFAULT 0,
	pushed_version TEXT NOT NULL DEFAULT '',
	push_error TEXT NOT NULL DEFAULT '',
	built INTEGER NOT NULL DEFAULT 0
);
`

// OwnerHost is the host the owner sits at as ym owner-host set it: "" for this host; set is false when it was never set.
func (s *Store) OwnerHost() (host string, set bool, err error) {
	err = s.db.QueryRow(`SELECT host FROM ym_owner_host WHERE id = 1`).Scan(&host)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return host, err == nil, err
}

// SetOwnerHost records the host the owner sits at, "" for this one.
func (s *Store) SetOwnerHost(host string) error {
	_, err := s.db.Exec(`INSERT INTO ym_owner_host (id, host) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET host = excluded.host`, host)
	return err
}

// ClearOwnerHost forgets the setting, so the owner sits wherever this host's relays are carried.
func (s *Store) ClearOwnerHost() error {
	_, err := s.db.Exec(`DELETE FROM ym_owner_host`)
	return err
}

// OwnerAt is the host the owner sits at, "" for this one: the one ym owner-host names, else the host carrying this one's relays.
func (c *Core) OwnerAt() string {
	if c.Store == nil {
		return ""
	}
	return c.Store.ownerAt()
}

func (s *Store) ownerAt() string {
	host, set, err := s.OwnerHost()
	if err == nil && set {
		if host == s.selfName() {
			return ""
		}
		return host
	}
	if r, err := s.RelaySelf(); err == nil {
		return r.Courier
	}
	return ""
}

// OwnerRef is the --host name that stands for the host the owner sits at, wherever a host is named.
const OwnerRef = "owner"

// ownerHostFor is the host the owner sits at, named in full, when ref is OwnerRef.
func (s *Store) ownerHostFor(ref string) (string, bool) {
	if !strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(ref), "@"), OwnerRef) {
		return "", false
	}
	if at := s.ownerAt(); at != "" {
		return at, true
	}
	return s.selfName(), true
}

// ownerSetHere reports whether ym owner-host made this host the owner's.
func (c *Core) ownerSetHere() bool {
	host, set, err := c.Store.OwnerHost()
	return err == nil && set && (host == "" || host == c.SelfName())
}

// HostVersion is the ym another host runs as this one last heard, and how the last push of this host's ym there went.
type HostVersion struct {
	Host, Version string
	// Built is when the commit of the host's build was made, zero when its build does not say.
	Built         time.Time
	Seen          time.Time
	Pushed        time.Time
	PushedVersion string
	PushError     string
}

// SeeVersion records that host runs ym version, built from a commit made at built, as a relay round trip with it said.
func (s *Store) SeeVersion(host, version string, built, at time.Time) error {
	var b int64
	if !built.IsZero() {
		b = built.Unix()
	}
	_, err := s.db.Exec(`INSERT INTO ym_host_versions (host, version, built, seen) VALUES (?, ?, ?, ?)
		ON CONFLICT(host) DO UPDATE SET version = excluded.version, built = excluded.built, seen = excluded.seen`, host, version, b, at.UnixNano())
	return err
}

// NotePush records a push of ym version to host at at, and why it failed when it did.
func (s *Store) NotePush(host, version string, at time.Time, failed error) error {
	why := ""
	if failed != nil {
		why = failed.Error()
	}
	_, err := s.db.Exec(`INSERT INTO ym_host_versions (host, pushed, pushed_version, push_error) VALUES (?, ?, ?, ?)
		ON CONFLICT(host) DO UPDATE SET pushed = excluded.pushed, pushed_version = excluded.pushed_version, push_error = excluded.push_error`,
		host, at.UnixNano(), version, why)
	return err
}

// HostVersions are the versions of ym the hosts this one trades relays with run, by host.
func (s *Store) HostVersions() (map[string]HostVersion, error) {
	rows, err := s.db.Query(`SELECT host, version, built, seen, pushed, pushed_version, push_error FROM ym_host_versions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]HostVersion{}
	for rows.Next() {
		var v HostVersion
		var built, seen, pushed int64
		if err := rows.Scan(&v.Host, &v.Version, &built, &seen, &pushed, &v.PushedVersion, &v.PushError); err != nil {
			return nil, err
		}
		if built > 0 {
			v.Built = time.Unix(built, 0)
		}
		if seen > 0 {
			v.Seen = time.Unix(0, seen)
		}
		if pushed > 0 {
			v.Pushed = time.Unix(0, pushed)
		}
		out[v.Host] = v
	}
	return out, rows.Err()
}

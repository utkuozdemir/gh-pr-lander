// Package store persists the small amount of state the tool keeps between
// runs: which PRs have auto-merge / auto-rerun / auto-rebase enabled, the
// auto-rebase queue order, the last auto-rerun time (for cooldowns), and
// whether background refreshes are paused. Everything else (retry counts, etc.)
// is derived live from the GitHub API, so the on-disk file stays tiny and
// disposable.
package store

import (
	"maps"
	"os"
	"path/filepath"
	"sort"
	"time"

	"gopkg.in/yaml.v3"
)

// DB is the in-memory representation of the persisted state.
type DB struct {
	AutoMerge map[string]bool
	// AutoMergeApprovals and AutoMergeAnyComments are the automerge conditions
	// of a PR: the number of approvals to wait for (2 or more), and the PRs
	// whose automerge does not wait for unresolved review comments. Waiting for
	// them is the default, so only the exceptions are kept.
	AutoMergeApprovals   map[string]int
	AutoMergeAnyComments map[string]bool
	// AutoMergeDelays is the PRs whose automerge was given its own delay
	// after a review, in place of the one the tool was started with. Zero is
	// no delay.
	AutoMergeDelays map[string]time.Duration

	AutoRerun     map[string]bool
	AutoRerunLast map[string]time.Time
	// AutoRebase maps each PR with auto-rebase on to its queue order. Only the
	// relative order of PRs on the same repo and base branch matters.
	AutoRebase map[string]int
	// Hidden is the PRs the owner chose not to look at.
	Hidden map[string]bool
	// Paused stops automatic background refreshes from GitHub.
	Paused bool
}

// dbData is the on-disk YAML shape.
type dbData struct {
	AutoMerge            []string       `yaml:"auto_merge,omitempty"`
	AutoMergeApprovals   map[string]int `yaml:"auto_merge_approvals,omitempty"`
	AutoMergeAnyComments []string       `yaml:"auto_merge_any_comments,omitempty"`
	AutoMergeDelays      map[string]int `yaml:"auto_merge_delay_minutes,omitempty"`

	AutoRerun     []string             `yaml:"auto_rerun,omitempty"`
	AutoRerunLast map[string]time.Time `yaml:"auto_rerun_last,omitempty"`
	AutoRebase    map[string]int       `yaml:"auto_rebase,omitempty"`
	Hidden        []string             `yaml:"hidden,omitempty"`
	Paused        bool                 `yaml:"paused,omitempty"`
}

// Path returns the location of the db file inside the data dir.
func Path(dataDir string) string {
	return filepath.Join(dataDir, "db.yaml")
}

// Load reads the db file. A missing file is not an error and yields empty maps.
func Load(dataDir string) (DB, error) {
	db := DB{
		AutoMerge:            make(map[string]bool),
		AutoMergeApprovals:   make(map[string]int),
		AutoMergeAnyComments: make(map[string]bool),
		AutoMergeDelays:      make(map[string]time.Duration),
		AutoRerun:            make(map[string]bool),
		AutoRerunLast:        make(map[string]time.Time),
		AutoRebase:           make(map[string]int),
		Hidden:               make(map[string]bool),
	}

	data, err := os.ReadFile(Path(dataDir))
	if err != nil {
		if os.IsNotExist(err) {
			return db, nil
		}

		return db, err
	}

	var d dbData
	if err := yaml.Unmarshal(data, &d); err != nil {
		return db, err
	}

	for _, key := range d.AutoMerge {
		db.AutoMerge[key] = true
	}

	for _, key := range d.AutoRerun {
		db.AutoRerun[key] = true
	}

	for _, key := range d.Hidden {
		db.Hidden[key] = true
	}

	for _, key := range d.AutoMergeAnyComments {
		db.AutoMergeAnyComments[key] = true
	}

	maps.Copy(db.AutoMergeApprovals, d.AutoMergeApprovals)

	for key, minutes := range d.AutoMergeDelays {
		db.AutoMergeDelays[key] = time.Duration(minutes) * time.Minute
	}

	maps.Copy(db.AutoRerunLast, d.AutoRerunLast)
	maps.Copy(db.AutoRebase, d.AutoRebase)
	db.Paused = d.Paused

	return db, nil
}

// Save writes the db file atomically (write temp, then rename).
func Save(dataDir string, db DB) error {
	d := dbData{Paused: db.Paused}

	for key := range db.AutoMerge {
		d.AutoMerge = append(d.AutoMerge, key)
	}

	sort.Strings(d.AutoMerge)

	for key := range db.AutoMergeAnyComments {
		d.AutoMergeAnyComments = append(d.AutoMergeAnyComments, key)
	}

	sort.Strings(d.AutoMergeAnyComments)

	if len(db.AutoMergeApprovals) > 0 {
		d.AutoMergeApprovals = db.AutoMergeApprovals
	}

	if len(db.AutoMergeDelays) > 0 {
		d.AutoMergeDelays = make(map[string]int, len(db.AutoMergeDelays))
		for key, delay := range db.AutoMergeDelays {
			d.AutoMergeDelays[key] = int(delay.Minutes())
		}
	}

	for key := range db.AutoRerun {
		d.AutoRerun = append(d.AutoRerun, key)
	}

	sort.Strings(d.AutoRerun)

	for key := range db.Hidden {
		d.Hidden = append(d.Hidden, key)
	}

	sort.Strings(d.Hidden)

	if len(db.AutoRebase) > 0 {
		d.AutoRebase = db.AutoRebase
	}

	if len(db.AutoRerunLast) > 0 {
		d.AutoRerunLast = make(map[string]time.Time, len(db.AutoRerunLast))
		for key, last := range db.AutoRerunLast {
			// Only persist timestamps for PRs that still have auto-rerun on.
			if db.AutoRerun[key] && !last.IsZero() {
				d.AutoRerunLast[key] = last
			}
		}
	}

	data, err := yaml.Marshal(d)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dataDir, ".db.yaml.*")
	if err != nil {
		return err
	}

	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()

		return err
	}

	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()

		return err
	}

	if err := tmp.Close(); err != nil {
		return err
	}

	return os.Rename(tmpName, Path(dataDir))
}

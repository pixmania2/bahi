package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// environment is environment.json: everything that affects the numbers. It
// is committed to a public repository, so it has no host name, user name,
// path or password. What cannot be found out is "".
type environment struct {
	CapturedAt time.Time `json:"captured_at"`
	Settings   settings  `json:"settings"`
	Machine    struct {
		Model    string `json:"model"`
		CPU      string `json:"cpu"`
		Cores    int    `json:"logical_cpus"`
		MemoryGB string `json:"memory_gib"` // what this system sees; WSL may get only a part
		OS       string `json:"os"`
		Kernel   string `json:"kernel"`
		WSL      string `json:"wsl"`
	} `json:"machine"`
	Docker struct {
		Engine   string `json:"engine"`
		System   string `json:"operating_system"`
		CPUs     string `json:"cpus"`
		MemoryGB string `json:"memory_gib"`
		Storage  string `json:"storage_driver"`
	} `json:"docker"`
	Postgres struct {
		Version  string            `json:"version"`
		Settings map[string]string `json:"settings"`          // these always
		Changed  map[string]string `json:"other_non_default"` // and whatever else is not the default
	} `json:"postgres"`
	Go string `json:"go"`
	K6 string `json:"k6"`
}

// settings must be the same for all results in one directory.
type settings struct {
	Commit        string `json:"commit"`      // the last one that changed anything but docs/
	Uncommitted   bool   `json:"uncommitted"` // there were other changes on top
	Warmup        string `json:"warmup"`
	Duration      string `json:"duration"`
	Accounts      int    `json:"accounts"`
	PoolSize      int    `json:"pool_size"`
	OpenUsers     int    `json:"open_mode_users"`
	LoadGenerator string `json:"load_generator"`
}

// alwaysRecorded are the PostgreSQL settings that matter here even if they
// have their default value.
var alwaysRecorded = []string{
	"autovacuum", "checkpoint_timeout", "commit_delay", "effective_cache_size", "fsync", "full_page_writes",
	"max_connections", "max_wal_size", "shared_buffers", "synchronous_commit", "wal_buffers", "wal_level", "wal_sync_method", "work_mem",
}

func readEnvironment(ctx context.Context, c config, conn *pgx.Conn) (*environment, error) {
	e := &environment{CapturedAt: time.Now().UTC().Truncate(time.Second), Go: runtime.Version()}
	e.Settings = settings{
		Commit:      command(ctx, "git", "log", "-1", "--format=%H", "--", ".", ":!docs"),
		Uncommitted: command(ctx, "git", "status", "--porcelain", "--", ".", ":!docs") != "",
		Warmup:      c.warmup.String(), Duration: c.duration.String(),
		Accounts: seedAccounts, PoolSize: poolSize, OpenUsers: openUsers,
		LoadGenerator: "k6 on the same machine as the service and the database",
	}
	if e.Settings.Commit == "" {
		return nil, errors.New("git log gives no commit; run this in the repository")
	}
	if e.K6 = command(ctx, c.k6, "version"); e.K6 == "" {
		return nil, fmt.Errorf("%s does not run; use make bench, which installs it", c.k6)
	}

	m := &e.Machine
	m.Cores = runtime.NumCPU()
	m.CPU = fileValue("/proc/cpuinfo", "model name")
	m.OS = strings.Trim(fileValue("/etc/os-release", "PRETTY_NAME"), `"`)
	m.Kernel = command(ctx, "uname", "-sr")
	if kb, err := strconv.ParseFloat(strings.TrimSuffix(fileValue("/proc/meminfo", "MemTotal"), " kB"), 64); err == nil {
		m.MemoryGB = decimal1(kb / (1 << 20))
	}
	if strings.Contains(strings.ToLower(m.Kernel), "microsoft") {
		// WSL can start Windows programs. WSLENV passes the variable that
		// makes wsl.exe write UTF-8 on to it.
		m.WSL, _, _ = strings.Cut(command(ctx, "env", "WSL_UTF8=1", "WSLENV=WSL_UTF8", "wsl.exe", "--version"), "\n")
		m.Model = command(ctx, "powershell.exe", "-NoProfile", "-Command",
			"$c = Get-CimInstance Win32_ComputerSystem; $c.Manufacturer + ' ' + $c.Model")
	} else if raw, err := os.ReadFile("/sys/class/dmi/id/product_name"); err == nil {
		m.Model = strings.TrimSpace(string(raw))
	}

	info := strings.Split(command(ctx, "docker", "info", "--format",
		"{{.ServerVersion}}|{{.OperatingSystem}}|{{.NCPU}}|{{.MemTotal}}|{{.Driver}}"), "|")
	if len(info) == 5 {
		d := &e.Docker
		d.Engine, d.System, d.CPUs, d.Storage = info[0], info[1], info[2], info[4]
		if b, err := strconv.ParseFloat(info[3], 64); err == nil {
			d.MemoryGB = decimal1(b / (1 << 30))
		}
	}
	return e, e.readPostgres(ctx, conn)
}

func (e *environment) readPostgres(ctx context.Context, conn *pgx.Conn) error {
	if err := conn.QueryRow(ctx, "select version()").Scan(&e.Postgres.Version); err != nil {
		return err
	}
	e.Postgres.Settings, e.Postgres.Changed = map[string]string{}, map[string]string{}
	// 'override' and 'client' are set by the server and by this connection.
	// The settings of the category File Locations are paths.
	rows, err := conn.Query(ctx, `
		select name, current_setting(name), name = any($1)
		  from pg_settings
		 where name = any($1)
		    or (source not in ('default', 'override', 'client', 'session') and category <> 'File Locations')`, alwaysRecorded)
	if err != nil {
		return err
	}
	var name, value string
	var always bool
	_, err = pgx.ForEachRow(rows, []any{&name, &value, &always}, func() error {
		if always {
			e.Postgres.Settings[name] = value
		} else {
			e.Postgres.Changed[name] = value
		}
		return nil
	})
	return err
}

// check refuses a directory with results that were measured with other
// settings: they do not belong in one table.
func (e *environment) check(dir string) error {
	path := environmentPath(dir)
	raw, err := os.ReadFile(path) // #nosec G304 -- a file of the result directory
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var before environment
	if err := json.Unmarshal(raw, &before); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if before.Settings != e.Settings {
		return fmt.Errorf("%s holds results with other settings.\nthere: %+v\nnow:   %+v\nUse another BENCH_NAME", dir, before.Settings, e.Settings)
	}
	return nil
}

// record writes environment.json. One that is there stays, because check
// found the same settings in it.
func (e *environment) record(dir string) error {
	path := environmentPath(dir)
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	return writeJSON(path, e)
}

func environmentPath(dir string) string { return filepath.Join(dir, "environment.json") }

// command returns the trimmed output of a program, "" if it fails.
func command(ctx context.Context, name string, args ...string) string {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output() // #nosec G204 -- fixed commands, and the caller's own k6
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.ReplaceAll(string(out), "\r", ""))
}

// fileValue returns the value of the first "key : value" or "key=value" line.
func fileValue(path, key string) string {
	raw, err := os.ReadFile(path) // #nosec G304 -- fixed system files
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(raw)) {
		if rest, found := strings.CutPrefix(line, key); found {
			return strings.TrimSpace(strings.TrimLeft(rest, " \t:="))
		}
	}
	return ""
}

func decimal1(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }

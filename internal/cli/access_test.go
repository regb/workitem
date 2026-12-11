package cli

import (
	"strings"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

// The operator lists, grants and revokes what items' agents may do; a
// refused agent is told what it lacks and how to grant it.
func TestAccessFromTheCommandLine(t *testing.T) {
	f := newClientFixture(t)
	a, b := f.create(t, "Alpha"), f.create(t, "Beta")
	operator := f.cfg.API
	f.cfg.API, _ = f.api.AgentClients(t, a.Id)
	f.errs.Reset()
	if code := Run(t.Context(), []string{"show", "--item", b.Id}, f.cfg); code == ExitOK || !strings.Contains(f.errs.String(), "wi access grant --item "+a.Id+" --on "+b.Id+" --level view") {
		t.Fatalf("refusal: %d %s", code, f.errs)
	}
	f.cfg.API = operator
	if out := f.run(t, "access", "grant", "--item", a.Id, "--on", b.Id, "--level", "view"); !strings.Contains(out, "may view item "+b.Id) {
		t.Fatal(out)
	}
	f.cfg.API, _ = f.api.AgentClients(t, a.Id)
	f.run(t, "show", "--item", b.Id)
	f.cfg.API = operator
	if code := Run(t.Context(), []string{"access", "grant", "--item", a.Id, "--level", "view"}, f.cfg); code != ExitUsage {
		t.Fatalf("grant without --on: %d", code)
	}
	var entries v1.ListAccessResponse
	f.decode(t, f.run(t, "access", "--json"), &entries)
	entryID := ""
	for _, entry := range entries.Entries {
		if entry.Target.GetKind() == v1.AccessTargetKind_ACCESS_TARGET_KIND_ITEM && entry.Target.Id == b.Id {
			entryID = entry.Id
		}
	}
	if entryID == "" {
		t.Fatal("missing item grant", entries.String())
	}
	f.run(t, "access", "revoke", entryID)
	if strings.Contains(f.run(t, "access"), b.Id) {
		t.Fatal("revoked entry listed")
	}
}

func TestAccessTargetGrants(t *testing.T) {
	f := newClientFixture(t)
	item := f.create(t, "Builder")
	tests := []struct {
		name string
		args []string
		kind v1.AccessTargetKind
		id   string
		repo string
	}{
		{"branch", []string{"--on-branch", "main", "--repo", "test"}, v1.AccessTargetKind_ACCESS_TARGET_KIND_BRANCH, "main", f.repo},
		{"profile", []string{"--on-profile", "test"}, v1.AccessTargetKind_ACCESS_TARGET_KIND_PROFILE, "test", ""},
		{"every item", []string{"--everything"}, v1.AccessTargetKind_ACCESS_TARGET_KIND_EVERY_ITEM, "", ""},
		{"every item in a repository", []string{"--everything", "--repo", "test"}, v1.AccessTargetKind_ACCESS_TARGET_KIND_EVERY_ITEM, "", f.repo},
		{"repository", []string{"--on-repo", "test"}, v1.AccessTargetKind_ACCESS_TARGET_KIND_REPOSITORY, f.repo, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"access", "grant", "--item", item.Id, "--level", "write", "--json"}, tt.args...)
			var granted v1.GrantAccessResponse
			f.decode(t, f.run(t, args...), &granted)
			target := granted.Entry.GetTarget()
			if target.GetKind() != tt.kind || target.GetId() != tt.id || target.GetRepositoryId() != tt.repo || granted.Entry.Level != v1.AccessLevel_ACCESS_LEVEL_WRITE {
				t.Fatal(granted.String())
			}
			if out := f.run(t, "access"); !strings.Contains(out, onText(target)) || !strings.Contains(out, "write") {
				t.Fatal(out)
			}
			f.run(t, "access", "revoke", granted.Entry.Id)
		})
	}
}

func TestAccessGrantUsage(t *testing.T) {
	f := newClientFixture(t)
	tests := [][]string{
		{"--on", "a", "--on-branch", "main", "--repo", "test"},
		{"--on-profile", "test", "--everything"},
		{"--on-profile", "test", "--on-placement-profile", "local"},
		{"--on-placement-profile", "local", "--everything"},
		{"--on-placement-profile", "local", "--repo", "test"},
		{"--on-branch", "main"},
		{"--on", "a", "--repo", "test"},
		{"--on-profile", "test", "--repo", "test"},
		{},
	}
	for _, flags := range tests {
		args := append([]string{"access", "grant", "--item", "builder", "--level", "view"}, flags...)
		f.errs.Reset()
		if code := Run(t.Context(), args, f.cfg); code != ExitUsage {
			t.Fatalf("%v: code=%d stderr=%s", args, code, f.errs)
		}
	}
	f.errs.Reset()
	if code := Run(t.Context(), []string{"access", "grant", "--item", "builder", "--on", "target", "--level", "integrate"}, f.cfg); code != ExitUsage || !strings.Contains(f.errs.String(), "control") || !strings.Contains(f.errs.String(), "write") {
		t.Fatalf("integrate refusal: %d %s", code, f.errs)
	}
}

// --for and --until set when a grant ends; neither leaves it until revoked.
func TestGrantExpiry(t *testing.T) {
	now := time.Date(2026, 12, 11, 20, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		forDuration, until string
		want               time.Time
	}{
		{"1h", "", now.Add(time.Hour)},
		{"30m", "", now.Add(30 * time.Minute)},
		{"2d", "", now.Add(48 * time.Hour)},
		{"", "2026-12-11T21:30:00+01:00", time.Date(2026, 12, 11, 20, 30, 0, 0, time.UTC)},
		{"", time.Date(2026, 12, 12, 9, 0, 0, 0, time.Local).Format("2006-01-02 15:04"), time.Date(2026, 12, 12, 9, 0, 0, 0, time.Local)},
	} {
		got, err := grantExpiry(tt.forDuration, tt.until, now)
		if err != nil || got == nil || !got.Equal(tt.want) {
			t.Fatalf("--for %q --until %q: %v %v", tt.forDuration, tt.until, got, err)
		}
	}
	if got, err := grantExpiry("", "", now); got != nil || err != nil {
		t.Fatalf("neither: %v %v", got, err)
	}
	for _, bad := range []string{"0", "-1h", "0d", "-2d", "d", "soon", "1.5d"} {
		if _, err := grantExpiry(bad, "", now); err == nil {
			t.Fatalf("--for %q accepted", bad)
		}
	}
	for _, bad := range []string{"tomorrow", "2026-12-11T20:00:00Z", "2026-12-11T19:59:59Z"} {
		if _, err := grantExpiry("", bad, now); err == nil {
			t.Fatalf("--until %q accepted", bad)
		}
	}
}

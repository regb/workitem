package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/regb/workitem/agentdriver/drivertest"
	protocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunIsolatedTests(m.Run))
}

func TestDriverConformance(t *testing.T) {
	drivertest.Run(t, drivertest.Suite{Driver: Name, Exchange: func(ctx context.Context, request protocol.Request) (protocol.Response, error) {
		if request.Operation == protocol.OperationConfigValidate {
			if _, err := parseConfig(request.Config); err != nil {
				return drivertest.ErrorResponse(err), err
			}
			return protocol.Response{ProtocolVersion: protocol.Version, ConfigValidation: &protocol.ConfigValidationResult{Valid: true}}, nil
		}
		result, err := conversationOperation(ctx, request)
		if err != nil {
			return drivertest.ErrorResponse(err), err
		}
		return protocol.Response{ProtocolVersion: protocol.Version, Conversation: &result}, nil
	}})
}

func TestConfiguration(t *testing.T) {
	c, err := parseConfig(nil)
	if err != nil || c.Executable != "codex" || c.Sandbox != "danger-full-access" || c.Approval != "never" {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	for _, raw := range []string{
		`{"unknown":true}`, `{"model":"-x"}`, `{"sandbox":"open"}`, `{"approval":"sometimes"}`,
		`{"overrides":["novalue"]}`, `{"overrides":["model_provider=x"]}`, `{"overrides":["-c=x"]}`, `{} {}`,
	} {
		if _, err := parseConfig(json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	c, err = parseConfig(json.RawMessage(`{"executable":"/opt/codex","sandbox":"workspace-write","approval":"on-request","overrides":["features.multi_agent=false"]}`))
	if err != nil || c.Sandbox != "workspace-write" || c.Approval != "on-request" || len(c.Overrides) != 1 {
		t.Fatalf("%+v %v", c, err)
	}
}

var fixtureBinding = sidecar{ThreadID: "01a26708-0d7a-7c52-86ea-379041b628da", Rollout: "sessions/2026/12/11/rollout-2026-12-11T22-35-10-01a26708-0d7a-7c52-86ea-379041b628da.jsonl"}

// fixture is a conversation directory holding the rollout of a real Codex
// 0.177.1 thread, recorded against a fake model: plain turns, a command,
// a steered turn, an interrupted one, a usage limit, and a turn after
// resuming in a new Codex home.
func fixture(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "rollout-0.177.1.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	locator := filepath.Join(dir, locatorName)
	if err := os.WriteFile(locator, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeSidecar(dir, fixtureBinding); err != nil {
		t.Fatal(err)
	}
	return locator
}

func summary(m protocol.HistoryMessage) string {
	parts := []string{}
	for _, p := range m.Parts {
		switch {
		case p.Thought != nil:
			parts = append(parts, "thought:"+p.Thought.Text)
		case p.Tool != nil:
			parts = append(parts, "tool:"+p.Tool.Name+"("+p.Tool.Input+")="+strings.TrimSpace(p.Tool.Output)+"/"+p.Tool.Status)
		case p.Image != nil:
			parts = append(parts, "image")
		default:
			parts = append(parts, p.Text)
		}
	}
	flags := ""
	if m.Aborted {
		flags += " aborted"
	}
	if m.Error {
		flags += " error:" + m.UsageProvider
	}
	return m.Role + flags + ": " + strings.Join(parts, " | ")
}

func TestHistoryOfARealRollout(t *testing.T) {
	locator := fixture(t)
	page, err := historyPage(locator, "", historyLimit)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, m := range page.Messages {
		got = append(got, summary(m))
	}
	want := []string{
		"user: hello there",
		"assistant: thought:Thinking about it. | Done: hello there",
		"user: please TOOL now",
		"assistant: tool:exec_command(echo hi)=hi/completed | thought:Thinking about it. | Done: please TOOL now",
		"user: SLOW one",
		"assistant: thought:Thinking about it.",
		"user: steer this",
		"assistant: thought:Thinking about it. | Done: steer this",
		"user: SLOW two",
		"assistant aborted: thought:Thinking about it.",
		"user: LIMIT please",
		"assistant error:codex: You’ve hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), visit https://chatgpt.com/settings/usage to purchase more credits or try again at 11:35 PM.",
		"user: after resume",
		"assistant: thought:Thinking about it. | Done: after resume",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("history:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The usage limit resets when the exhausted 5-hour window does, as the
	// snapshot before the failure says.
	limit := page.Messages[11]
	if limit.UsageResetsAt != time.Unix(1797028513, 0).UTC().Format(time.RFC3339) {
		t.Fatalf("reset: %q", limit.UsageResetsAt)
	}
	// User messages keep Codex's item IDs, which the runtime links prompts
	// to; replies are named by turn and segment.
	if page.Messages[0].ID != "01a26708-0dbf-7921-af9b-e203a5e5e6fd" || page.Messages[5].ID != assistantID("01a26708-0dea-7931-95c5-d760a17416b7", 0) || page.Messages[7].ID != assistantID("01a26708-0dea-7931-95c5-d760a17416b7", 1) {
		t.Fatalf("IDs: %s %s %s", page.Messages[0].ID, page.Messages[5].ID, page.Messages[7].ID)
	}
	// Paging.
	older, err := historyPage(locator, page.Messages[2].ID, 1)
	if err != nil || len(older.Messages) != 1 || older.Messages[0].ID != page.Messages[1].ID || !older.HasMore || older.BeforeID != page.Messages[1].ID {
		t.Fatalf("page: %+v %v", older, err)
	}
	if _, err := historyPage(locator, "missing", 10); err == nil {
		t.Fatal("unknown entry accepted")
	}
}

func TestFactsAndObservationOfARealRollout(t *testing.T) {
	locator := fixture(t)
	data, _ := os.ReadFile(locator)
	lines := bytes.Split(bytes.TrimRight(data, "\n"), []byte("\n"))
	response, err := conversationOperation(context.Background(), protocol.Request{Operation: protocol.OperationConversationDecode, Conversation: &protocol.ConversationRequest{StartLine: 1, Lines: append(lines, []byte("{broken"))}})
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Decoded) != len(lines)+1 || response.Decoded[len(lines)] {
		t.Fatalf("decoded: %v", response.Decoded)
	}
	terminal := []string{}
	for _, f := range response.Facts {
		if f.Terminal {
			terminal = append(terminal, f.StopReason+"/"+f.UsageProvider)
		}
	}
	if strings.Join(terminal, " ") != "end_turn/ end_turn/ end_turn/ aborted/ usage_limit/codex end_turn/" {
		t.Fatalf("terminal facts: %v", terminal)
	}
	obs, warnings := observe(locator, time.Now())
	if len(warnings) > 0 || !obs.Exists || obs.InferredTurnState != "idle" || obs.LastUserPrompt == nil || obs.LastTerminalAssistant == nil || obs.LastToolActivity == nil || obs.Source != rolloutFormat {
		t.Fatalf("observation: %+v %v", obs, warnings)
	}
	if cwd, err := rolloutCWD(locator); err != nil || cwd != "/work/repo" {
		t.Fatalf("cwd %q %v", cwd, err)
	}
	// A rollout ending in the usage limit is a failed turn.
	truncated := filepath.Join(t.TempDir(), "limit.jsonl")
	if err := os.WriteFile(truncated, append(bytes.Join(lines[:68], []byte("\n")), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if obs, _ := observe(truncated, time.Now()); obs.InferredTurnState != "failed" || obs.LastTerminalAssistant.StopReason != "usage_limit" {
		t.Fatalf("failed observation: %+v", obs)
	}
	// A turn under way, and a last line still being written.
	running := filepath.Join(t.TempDir(), "running.jsonl")
	if err := os.WriteFile(running, append(append(bytes.Join(lines[:74], []byte("\n")), '\n'), []byte(`{"timestamp":"x","type":"event_m`)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if obs, _ := observe(running, time.Now()); obs.InferredTurnState != "incomplete" || obs.MalformedLines != 0 {
		t.Fatalf("running observation: %+v", obs)
	}
	missing, _ := observe(filepath.Join(t.TempDir(), "none.jsonl"), time.Now())
	if missing.Exists || missing.UnavailableReason == "" {
		t.Fatalf("missing: %+v", missing)
	}
}

func TestForkCopiesTheRolloutUnderItsName(t *testing.T) {
	source := fixture(t)
	target := filepath.Join(t.TempDir(), "fork", locatorName)
	if err := forkConversation(source, target); err != nil {
		t.Fatal(err)
	}
	if s, ok, err := readSidecar(filepath.Dir(target)); err != nil || !ok || s != fixtureBinding {
		t.Fatalf("sidecar %v %v %v", s, ok, err)
	}
	original, _ := os.ReadFile(source)
	copied, _ := os.ReadFile(target)
	if !bytes.Equal(original, copied) {
		t.Fatal("fork changed the rollout")
	}
	// The source is untouched by writes to the copy.
	f, _ := os.OpenFile(target, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("{}\n")
	f.Close()
	if after, _ := os.ReadFile(source); !bytes.Equal(after, original) {
		t.Fatal("fork shares the source's file")
	}
	if err := forkConversation(source, target); err == nil {
		t.Fatal("fork over an existing conversation")
	}
	// A conversation whose agent never ran forks to an empty one, whether wi
	// created its locator yet or not.
	empty := filepath.Join(t.TempDir(), locatorName)
	if err := forkConversation(empty, filepath.Join(t.TempDir(), "f", locatorName)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	forked := filepath.Join(t.TempDir(), "f", locatorName)
	if err := forkConversation(empty, forked); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(forked); err != nil || info.Size() != 0 {
		t.Fatalf("fork of an empty conversation: %v %v", info, err)
	}
	// Lines without a thread binding are not a conversation Codex can resume.
	unbound := filepath.Join(t.TempDir(), locatorName)
	if err := os.WriteFile(unbound, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := forkConversation(unbound, filepath.Join(t.TempDir(), "f", locatorName)); err == nil {
		t.Fatal("forked lines without a thread binding")
	}
}

// The locator mirrors the rollout Codex writes in a runtime's own home,
// line by line, and restores it for the next runtime.
func TestTheLocatorMirrorsTheRollout(t *testing.T) {
	locator := fixture(t)
	original, _ := os.ReadFile(locator)
	// A runtime stopped while writing left half a line.
	f, _ := os.OpenFile(locator, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"timestamp":"x","type":"ev`)
	f.Close()
	rollout := filepath.Join(t.TempDir(), "home", filepath.FromSlash(fixtureBinding.Rollout))
	m, err := restoreRollout(locator, rollout)
	if err != nil {
		t.Fatal(err)
	}
	restored, _ := os.ReadFile(rollout)
	if now, _ := os.ReadFile(locator); !bytes.Equal(restored, original) || !bytes.Equal(now, original) {
		t.Fatal("restored rollout differs, or the partial line stayed")
	}
	// Complete lines are copied; a line being written waits.
	w, _ := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0)
	w.WriteString("{\"type\":\"event_msg\",\"payload\":{}}\n{\"type\":")
	if err := m.sync(); err != nil {
		t.Fatal(err)
	}
	if now, _ := os.ReadFile(locator); string(now[len(original):]) != "{\"type\":\"event_msg\",\"payload\":{}}\n" {
		t.Fatalf("mirrored: %q", now[len(original):])
	}
	w.WriteString("\"x\"}\n")
	w.Close()
	if err := m.close(); err != nil {
		t.Fatal(err)
	}
	final, _ := os.ReadFile(locator)
	if again, _ := os.ReadFile(rollout); !bytes.Equal(final, again) {
		t.Fatal("locator lags the rollout after close")
	}
	// A rewritten rollout replaces the locator.
	m, err = restoreRollout(locator, rollout)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(rollout, []byte("{\"type\":\"session_meta\"}\n"), 0o600)
	if err := m.close(); err != nil {
		t.Fatal(err)
	}
	if now, _ := os.ReadFile(locator); string(now) != "{\"type\":\"session_meta\"}\n" {
		t.Fatalf("rewrite: %q", now)
	}
	// A link planted in place of the locator is refused.
	os.Remove(locator)
	os.Symlink("/etc/hosts", locator)
	if _, err := restoreRollout(locator, rollout); err == nil {
		t.Fatal("followed a planted link")
	}
	// A new thread's locator must not exist yet.
	fresh := filepath.Join(t.TempDir(), locatorName)
	if m, err := newMirror(fresh, rollout); err != nil {
		t.Fatal(err)
	} else if m.close() != nil {
		t.Fatal("close")
	}
	if _, err := newMirror(fresh, rollout); err == nil {
		t.Fatal("new mirror over an existing conversation")
	}
}

func TestSidecarStaysInsideTheConversation(t *testing.T) {
	dir := t.TempDir()
	for _, rollout := range []string{"../x/rollout-a-01a26708-0d7a.jsonl", "sessions/2026/12/11/../../../../etc/rollout-01a26708-0d7a.jsonl", "/abs/rollout.jsonl", "sessions/2026/12/11/rollout-x-other.jsonl"} {
		data, _ := json.Marshal(sidecar{ThreadID: "01a26708-0d7a", Rollout: rollout})
		os.WriteFile(filepath.Join(dir, sidecarName), data, 0o600)
		if _, _, err := readSidecar(dir); err == nil {
			t.Errorf("accepted rollout %q", rollout)
		}
		if err := writeSidecar(dir, sidecar{ThreadID: "01a26708-0d7a", Rollout: rollout}); err == nil {
			t.Errorf("wrote rollout %q", rollout)
		}
	}
	if _, ok := sessionsRelative("/private/tmp/wi-codex-1/home/sessions/2026/12/11/rollout-2026-12-11T22-35-10-01a26708-0d7a.jsonl", "01a26708-0d7a"); !ok {
		t.Fatal("rollout under the sessions link refused")
	}
	if _, ok := sessionsRelative("/elsewhere/rollout-01a26708-0d7a.jsonl", "01a26708-0d7a"); ok {
		t.Fatal("rollout outside sessions accepted")
	}
}

func TestUsageLimitsAndAuthFailuresAreClassified(t *testing.T) {
	for raw, want := range map[string]string{
		`"usageLimitExceeded"`: reasonUsageLimit, `"usage_limit_exceeded"`: reasonUsageLimit, `"rateLimitExceeded"`: reasonUsageLimit,
		`{"responseTooManyFailedAttempts":{"httpStatusCode":429}}`: reasonUsageLimit,
		`{"httpConnectionFailed":{"http_status_code":429}}`:        reasonUsageLimit,
		`"unauthorized"`: reasonAuthFailed, `{"httpConnectionFailed":{"httpStatusCode":401}}`: reasonAuthFailed,
		`"contextWindowExceeded"`: "", `"sessionBudgetExceeded"`: "", `"somethingNew"`: "", `null`: "", `{"responseStreamDisconnected":{"httpStatusCode":null}}`: "",
	} {
		if got := classify(json.RawMessage(raw), ""); got != want {
			t.Errorf("%s: %q, want %q", raw, got, want)
		}
	}
	if classify(nil, "unexpected status 401: auth error code: invalid_api_key") != reasonAuthFailed {
		t.Fatal("auth error text")
	}
}

func TestUsageResetTimes(t *testing.T) {
	at := time.Date(2026, 12, 11, 22, 0, 0, 0, time.Local)
	exhausted := rateLimitSnapshot{Primary: &rateLimitWindow{UsedPercent: 100, ResetsAt: 1000}, Secondary: &rateLimitWindow{UsedPercent: 100, ResetsAt: 2000}}
	if got := usageReset(exhausted, "", at); got.Unix() != 2000 {
		t.Fatalf("latest exhausted window: %v", got)
	}
	unknown := rateLimitSnapshot{Primary: &rateLimitWindow{UsedPercent: 100}}
	if got := usageReset(unknown, "", at); !got.IsZero() {
		t.Fatalf("unknown reset: %v", got)
	}
	open := rateLimitSnapshot{Primary: &rateLimitWindow{UsedPercent: 40, ResetsAt: 1000}}
	if got := usageReset(open, "try again at 11:35 PM.", at); !got.Equal(time.Date(2026, 12, 11, 23, 36, 0, 0, time.Local)) {
		t.Fatalf("time of day: %v", got)
	}
	if got := usageReset(open, "try again at 9:05 AM.", at); !got.Equal(time.Date(2026, 12, 12, 9, 6, 0, 0, time.Local)) {
		t.Fatalf("next morning: %v", got)
	}
	if got := usageReset(open, "or try again at Nov 11th, 2027 3:37 PM.", at); !got.Equal(time.Date(2027, 11, 11, 15, 38, 0, 0, time.Local)) {
		t.Fatalf("date: %v", got)
	}
	if got := usageReset(open, "no time", at); !got.IsZero() {
		t.Fatalf("none: %v", got)
	}
	// Another limit's snapshot says nothing about Codex's.
	other := "other"
	if s := (wireRateLimits{LimitID: &other, Primary: &wireWindow{UsedPercent: 100}}).snapshot(); s.Primary != nil {
		t.Fatal("other limit merged")
	}
}

func TestReasoningLevelsMapOntoCodexEfforts(t *testing.T) {
	rt := &runtime{efforts: map[string][]string{"m": {"low", "medium", "high"}, "deep": {"low", "high", "xhigh", "max", "ultra"}}}
	for _, c := range []struct{ model, level, want string }{
		{"m", "high", "high"}, {"m", "max", "high"}, {"m", "off", "low"}, {"deep", "medium", "low"}, {"deep", "max", "max"}, {"unknown", "minimal", "minimal"}, {"unknown", "off", "none"},
	} {
		if got := rt.codexEffort(context.Background(), c.model, c.level); got != c.want {
			t.Errorf("%s %s: %q, want %q", c.model, c.level, got, c.want)
		}
	}
	for effort, want := range map[string]string{"none": "off", "ultra": "max", "xhigh": "xhigh", "": "", "weird": ""} {
		if got := wiReasoning(effort); got != want {
			t.Errorf("%q: %q", effort, got)
		}
	}
}

func TestModelCatalogFromModelList(t *testing.T) {
	var result modelListResult
	if err := json.Unmarshal([]byte(`{"data":[
		{"id":"gpt-a","model":"gpt-a","displayName":"A","description":"Fast","hidden":false,"isDefault":true,"defaultReasoningEffort":"medium","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"medium"},{"reasoningEffort":"ultra"}],"inputModalities":["text","image"]},
		{"id":"gpt-h","model":"gpt-h","displayName":"H","hidden":true,"supportedReasoningEfforts":[]},
		{"id":"gpt-b","model":"gpt-b","displayName":"B","supportedReasoningEfforts":[]}]}`), &result); err != nil {
		t.Fatal(err)
	}
	catalog := addModels(protocol.ModelCatalog{}, result)
	if len(catalog.Models) != 2 || catalog.Default != "gpt-a" || catalog.DefaultReasoning != "medium" {
		t.Fatalf("%+v", catalog)
	}
	a := catalog.Models[0]
	if !a.Reasoning || strings.Join(a.Levels, ",") != "low,medium,max" || !a.ImageInput || catalog.Models[1].Reasoning {
		t.Fatalf("%+v", catalog.Models)
	}
}

func TestOverlayHome(t *testing.T) {
	account := t.TempDir()
	os.WriteFile(filepath.Join(account, "auth.json"), []byte(`{"tokens":{}}`), 0o600)
	os.WriteFile(filepath.Join(account, "config.toml"), []byte("model = \"gpt-x\"\ncheck_for_update_on_startup = true\n[projects.\"/elsewhere\"]\ntrust_level = \"untrusted\"\n"), 0o600)
	os.WriteFile(filepath.Join(account, "AGENTS.md"), []byte("global instructions"), 0o600)
	before, _ := os.ReadFile(filepath.Join(account, "config.toml"))
	cwd := t.TempDir()
	o, err := makeOverlay(homeOptions{Environment: map[string]string{homeVariable: account}, CWD: cwd, Trusted: true, Skills: []protocol.Skill{{Name: "wi", Files: []protocol.SkillFile{{Path: "SKILL.md", Data: []byte("skill")}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(filepath.Join(o.Home, "sessions")); err != nil || !info.IsDir() {
		t.Fatalf("sessions: %v", err)
	}
	for _, name := range []string{"auth.json", "auth.lock"} {
		if target, err := os.Readlink(filepath.Join(o.Home, name)); err != nil || target != filepath.Join(account, name) {
			t.Fatalf("%s: %q %v", name, target, err)
		}
	}
	config, err := readConfig(filepath.Join(o.Home, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	projects := config["projects"].(map[string]any)
	if config["model"] != "gpt-x" || config["check_for_update_on_startup"] != false || projects[cwd].(map[string]any)["trust_level"] != "trusted" || projects["/elsewhere"].(map[string]any)["trust_level"] != "untrusted" {
		t.Fatalf("config: %v", config)
	}
	if data, err := os.ReadFile(filepath.Join(o.Skills, "wi", "SKILL.md")); err != nil || string(data) != "skill" {
		t.Fatalf("skill: %q %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(o.Home, "AGENTS.md")); err != nil || string(data) != "global instructions" {
		t.Fatalf("global instructions: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(o.Home, "AGENTS.override.md")); !os.IsNotExist(err) {
		t.Fatalf("override: %v", err)
	}
	if after, _ := os.ReadFile(filepath.Join(account, "config.toml")); !bytes.Equal(before, after) {
		t.Fatal("account configuration changed")
	}
	env := strings.Join(codexEnvironment(map[string]string{homeVariable: account, apiKeyVariable: "sk", "TMUX": "x", "KEEP": "1"}, o.Home), "\n")
	if strings.Contains(env, account) || strings.Contains(env, "sk") || strings.Contains(env, "TMUX") || !strings.Contains(env, "KEEP=1") || !strings.Contains(env, homeVariable+"="+o.Home) {
		t.Fatalf("environment: %s", env)
	}
	o.remove()
	if _, err := os.Stat(o.Home); !os.IsNotExist(err) {
		t.Fatal("overlay survived")
	}
	if entries, _ := os.ReadDir(account); len(entries) != 3 {
		t.Fatalf("account home touched: %v", entries)
	}
	// An API key logs the overlay in by itself: no login is linked.
	o, err = makeOverlay(homeOptions{Environment: map[string]string{homeVariable: account, apiKeyVariable: "sk-test"}, CWD: cwd})
	if err != nil {
		t.Fatal(err)
	}
	defer o.remove()
	if _, err := os.Lstat(filepath.Join(o.Home, "auth.json")); !os.IsNotExist(err) || o.APIKey != "sk-test" {
		t.Fatalf("API key overlay links a login: %v", err)
	}
	// A broken configuration is reported, not replaced.
	os.WriteFile(filepath.Join(account, "config.toml"), []byte("model = "), 0o600)
	if _, err := makeOverlay(homeOptions{Environment: map[string]string{homeVariable: account}, CWD: cwd}); err == nil {
		t.Fatal("broken configuration accepted")
	}
}

func TestVersions(t *testing.T) {
	for _, c := range []struct {
		version string
		ok      bool
	}{{"codex-cli 0.177.1", true}, {"0.177.0", true}, {"codex-cli 0.178.2", true}, {"1.0.0", true}, {"codex-cli 0.176.9", false}, {"codex-cli 0.160.0", false}, {"dev", false}} {
		if err := checkVersion(c.version); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.version, err)
		}
	}
}

// Overlays of drivers that are gone are removed, with their links but not
// what the links point to; a live driver's overlay stays.
func TestStaleOverlaysAreSwept(t *testing.T) {
	dir := t.TempDir()
	login := filepath.Join(t.TempDir(), "auth.json")
	if err := os.WriteFile(login, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	overlayAt := func(name string, pid int) string {
		root := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Join(root, "home"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(login, filepath.Join(root, "home", "auth.json")); err != nil {
			t.Fatal(err)
		}
		if pid != 0 {
			if err := os.WriteFile(filepath.Join(root, ownerFile), []byte(fmt.Sprint(pid)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	gone := exec.Command("true")
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	stale := overlayAt(overlayPrefix+"stale", gone.Process.Pid)
	live := overlayAt(overlayPrefix+"live", os.Getppid())
	unowned := overlayAt(overlayPrefix+"unowned", 0)
	other := overlayAt("other-stale", gone.Process.Pid)
	sweepOverlays(dir)
	if _, err := os.Lstat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale overlay kept: %v", err)
	}
	for _, kept := range []string{live, unowned, other, login} {
		if _, err := os.Lstat(kept); err != nil {
			t.Fatalf("%s removed: %v", kept, err)
		}
	}
}

// In a process sandbox, Codex gets a certificate bundle in place of the
// system trust store it cannot reach; elsewhere its trust is left alone.
func TestSandboxedCodexGetsACertificateBundle(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{}, ""},
		{map[string]string{"NIX_SSL_CERT_FILE": "/nix/certs.pem"}, ""},
		{map[string]string{slotIsolationVariable: "process", "NIX_SSL_CERT_FILE": "/nix/certs.pem"}, "/nix/certs.pem"},
		{map[string]string{slotIsolationVariable: "process", "SSL_CERT_FILE": "/mine.pem", "NIX_SSL_CERT_FILE": "/nix/certs.pem"}, ""},
		{map[string]string{slotIsolationVariable: "container", "NIX_SSL_CERT_FILE": "/nix/certs.pem"}, ""},
	} {
		if got := sandboxCertificates(c.env); got != c.want {
			t.Errorf("%v: %q, want %q", c.env, got, c.want)
		}
	}
	if got := sandboxCertificates(map[string]string{slotIsolationVariable: "process"}); got == "" {
		if _, err := os.Stat("/etc/ssl/cert.pem"); err == nil {
			t.Error("no system bundle in a sandbox")
		}
	}
}

// A tool item of a kind newer than the driver shows what it holds, not an
// empty call.
func TestUnknownToolItemsShowTheirFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	lines := strings.Join([]string{
		`{"timestamp":"2026-12-13T10:00:00.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
		`{"timestamp":"2026-12-13T10:00:01.000Z","type":"event_msg","payload":{"type":"item_completed","turn_id":"t1","item":{"type":"Extension","id":"x1","status":"completed","name":"codemode","input":{"script":"run()"}}}}`,
		`{"timestamp":"2026-12-13T10:00:02.000Z","type":"event_msg","payload":{"type":"item_completed","turn_id":"t1","item":{"type":"Sleep","id":"x2"}}}`,
		`{"timestamp":"2026-12-13T10:00:03.000Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"t1"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	messages, err := readHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	var tools []protocol.HistoryTool
	for _, m := range messages {
		for _, part := range m.Parts {
			if part.Tool != nil {
				tools = append(tools, *part.Tool)
			}
		}
	}
	if len(tools) != 2 {
		t.Fatalf("tools: %+v", tools)
	}
	if tools[0].Name != "Extension" || !strings.Contains(tools[0].Input, `"name": "codemode"`) || !strings.Contains(tools[0].Input, `"script": "run()"`) || strings.Contains(tools[0].Input, `"x1"`) {
		t.Fatalf("extension: %+v", tools[0])
	}
	if tools[1].Name != "Sleep" || tools[1].Input != "" {
		t.Fatalf("an item with nothing else shows no input: %+v", tools[1])
	}
}

package accountsignin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Screens recorded from the agents' sign-ins, their codes and challenges
// replaced.
const (
	piScreen     = "Select OpenAI Codex login method: Device code login (headless)\r\nOpen https://auth.openai.com/codex/device and enter code: AB12-CD34E\r\nWaiting for authentication...\r\n"
	codexScreen  = "\r\nWelcome to Codex [v\x1b[90m0.177.1\x1b[0m]\r\n\r\nFollow these steps to sign in with ChatGPT using device code authorization:\r\n\r\n1. Open this link in your browser and sign in to your account\r\n   \x1b[94mhttps://auth.openai.com/codex/device\x1b[0m\r\n\r\n2. Enter this one-time code \x1b[90m(expires in 15 minutes)\x1b[0m\r\n   \x1b[94mZX9Y-8W7VU\x1b[0m\r\n\r\n"
	claudeLogin  = "Opening browser to sign in…\nIf the browser didn't open, visit:\n\x1b]8;;https://claude.ai/oauth/authorize?code=true&state=s1\x07https://claude.ai/oauth/authorize?code=true&state=s1\x1b]8;;\x07\nPaste code here if prompted > "
	claudeSetup  = "\x1b[2GBrowser\x1b[10Gdidn't\x1b[17Gopen?\x1b[23GUse\x1b[27Gthe\x1b[31GURL\x1b[35Gbelow\r\r\n\x1b]8;id=1lh7xno;https://claude.ai/oauth/authorize?a=b&state=s2\x07\x1b[38;2;168;168;168mhttps://claude.ai/oauth/authorize?a=b&state=s2\x1b[39m\x1b]8;;\x07\r\r\n\x1b[2GPaste\x1b[8Gcode\x1b[13Ghere\x1b[18Gif\x1b[21Gprompted\r\r\n\x1b[2G>"
	claudeToken  = "\x1b[2G\x1b[32m✓\x1b[39m\x1b[4GLong-lived\x1b[15Gauthentication\x1b[30Gtoken\x1b[36Gcreated\r\r\n\x1b[2Gsk-ant-oat01-ABCdef_123-xyzXYZ0987654321abcdefABCDEF\r\r\n"
	foreignLinks = "visit https://evil.example/claude.ai and https://user:pw@claude.ai/x and http://claude.ai/y\n"
)

func TestParseSignInScreens(t *testing.T) {
	pi := Parse([]byte(piScreen))
	if pi.URL != "https://auth.openai.com/codex/device" || pi.UserCode != "AB12-CD34E" || pi.AcceptsCode || pi.Token != "" {
		t.Fatalf("pi = %+v", pi)
	}
	codex := Parse([]byte(codexScreen))
	if codex.URL != "https://auth.openai.com/codex/device" || codex.UserCode != "ZX9Y-8W7VU" || codex.AcceptsCode {
		t.Fatalf("codex = %+v", codex)
	}
	login := Parse([]byte(claudeLogin))
	if login.URL != "https://claude.ai/oauth/authorize?code=true&state=s1" || !login.AcceptsCode || login.UserCode != "" {
		t.Fatalf("claude login = %+v", login)
	}
	setup := Parse([]byte(claudeSetup))
	if setup.URL != "https://claude.ai/oauth/authorize?a=b&state=s2" || !setup.AcceptsCode {
		t.Fatalf("setup-token = %+v", setup)
	}
	token := Parse([]byte(claudeSetup + claudeToken))
	if token.Token != "sk-ant-oat01-ABCdef_123-xyzXYZ0987654321abcdefABCDEF" {
		t.Fatalf("token = %q", token.Token)
	}
	if foreign := Parse([]byte(foreignLinks)); foreign.URL != "" {
		t.Fatalf("followed a link off the providers' hosts: %+v", foreign)
	}
}

func TestText(t *testing.T) {
	if got := strings.TrimSpace(Text([]byte("\x1b[2GPaste\x1b[8Gcode\x1b[0m"))); got != "Paste code" {
		t.Fatalf("%q", got)
	}
}

// A session runs its command in a terminal, reads its screen, takes an
// answer and ends; Stop ends one that waits.
func TestSessionAnswersAndStops(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "signin")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n[ -t 0 ] || { echo no terminal; exit 3; }\necho 'visit https://claude.ai/oauth/authorize?x=1'\nprintf 'Paste code here if prompted > '\nread code\necho \"sk-ant-oat01-${code}abcdefghijklmnopqrstuv\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := Start(Spec{Command: []string{script}, Env: []string{"PATH=/usr/bin:/bin"}, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.After(10 * time.Second)
	for !Parse(s.Output()).AcceptsCode {
		select {
		case <-s.Seen():
		case <-deadline:
			t.Fatalf("no prompt: %q", s.Output())
		}
	}
	if err := s.Answer("given"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Done():
	case <-deadline:
		t.Fatal("did not end")
	}
	if got := Parse(s.Output()).Token; got != "sk-ant-oat01-givenabcdefghijklmnopqrstuv" {
		t.Fatalf("token %q in %q", got, s.Output())
	}
	s.Stop()

	waiting, err := Start(Spec{Command: []string{"/bin/sleep", "60"}, Env: []string{"PATH=/usr/bin:/bin"}, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() { waiting.Stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not end the command")
	}
}

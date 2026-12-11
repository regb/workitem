package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/regb/workitem/internal/agentdriver/codex/websocket"
)

// tui is a fake `codex resume THREAD --remote unix://PATH -C DIR`: it
// joins the app server as a second client, prints what the thread says,
// and reads lines as the person typing:
//
//	/quit       exits
//	/fail       exits with status 4
//	/model M    starts the next turn with model M, as Codex's /model does
//	anything    starts a turn with that text
func tui(args []string) int {
	var thread, remote string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--remote" && i+1 < len(args):
			remote = strings.TrimPrefix(args[i+1], "unix://")
			i++
		case args[i] == "-C" && i+1 < len(args):
			i++
		case !strings.HasPrefix(args[i], "-") && thread == "":
			thread = args[i]
		}
	}
	logCall("tui", map[string]any{"args": args, "home": os.Getenv("CODEX_HOME")})
	if thread == "" || remote == "" {
		fmt.Fprintln(os.Stderr, "fake codex: resume needs a thread and --remote")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	ws, err := websocket.Dial(ctx, remote)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake codex:", err)
		return 1
	}
	var quitting atomic.Bool
	defer func() { quitting.Store(true); ws.Close() }()
	var mu sync.Mutex
	next := 0
	send := func(method string, params any) {
		mu.Lock()
		defer mu.Unlock()
		next++
		data, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": next, "method": method, "params": params})
		ws.Write(data)
	}
	send("initialize", map[string]any{"clientInfo": map[string]string{"name": "codex-tui", "version": version()}})
	send("thread/resume", map[string]any{"threadId": thread})
	fmt.Println("Resumed " + thread)
	go func() {
		scanner := bufio.NewScanner(ws)
		scanner.Buffer(make([]byte, 1<<20), 64<<20)
		for scanner.Scan() {
			var m struct {
				Method string `json:"method"`
				Params struct {
					ThreadID string `json:"threadId"`
					Item     struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"item"`
				} `json:"params"`
			}
			if json.Unmarshal(scanner.Bytes(), &m) == nil && m.Method == "item/completed" && m.Params.ThreadID == thread && m.Params.Item.Type == "agentMessage" {
				fmt.Println("Codex: " + m.Params.Item.Text)
			}
		}
		// The server went away: Codex's TUI exits with it.
		if !quitting.Load() {
			os.Exit(5)
		}
	}()
	model := ""
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		line := strings.TrimSpace(in.Text())
		switch {
		case line == "":
		case line == "/quit":
			return 0
		case line == "/fail":
			return 4
		case strings.HasPrefix(line, "/model "):
			model = strings.TrimSpace(strings.TrimPrefix(line, "/model "))
		default:
			params := map[string]any{"threadId": thread, "input": []any{map[string]any{"type": "text", "text": line}}}
			if model != "" {
				params["model"] = model
			}
			send("turn/start", params)
		}
	}
	return 0
}

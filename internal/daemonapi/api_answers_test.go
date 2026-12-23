package daemonapi_test

import (
	"strings"
	"testing"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/apitest"
	"github.com/regb/workitem/internal/apitransport"
)

// An agent's answer goes back to whoever asked: an item that messages
// another, not its delegation, hears of the turn that answers it, and its
// own turn answering that notice is not bounced back.
func TestAnswersGoBackToTheItemThatAsked(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	asker, _ := activeItem(t, f, repo, "Asker")
	startAgent(t, f, asker.Id)
	answerer, _ := activeItem(t, f, repo, "Answerer")
	startAgent(t, f, answerer.Id)
	userMessages := func(item string) []string {
		var out []string
		for _, m := range call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: item}).Messages {
			if m.Role == v1.MessageRole_MESSAGE_ROLE_USER {
				out = append(out, messageText(m))
			}
		}
		return out
	}
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + asker.Id, Target: itemAccessTarget(answerer.Id), Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})
	accessSend(t, accessRuntimeClients(t, f, asker.Id), &v1.SendMessageRequest{ItemId: answerer.Id, Text: "what do you think"})
	eventually(t, "the asker's notice", func() bool {
		for _, text := range userMessages(asker.Id) {
			if strings.HasPrefix(text, "wi notice: the item you messaged") && strings.Contains(text, "what do you think") {
				return true
			}
		}
		return false
	})
	// The turn answered an item's agent: it is not unread for the person
	// whose item it is.
	eventually(t, "the answering item to read as read", func() bool {
		return !call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: answerer.Id}).Observation.GetUnread()
	})
	apitest.WaitIdle(t, f.Clients, asker.Id)
	time.Sleep(time.Second)
	for _, text := range userMessages(answerer.Id) {
		if strings.HasPrefix(text, "wi notice:") {
			t.Fatalf("the answer to a notice bounced back: %q", text)
		}
	}
}

// A delegation's agent may message the item that delegated it, its user.
// When a turn answers a notice from a delegation further down, the item's
// owner still hears of it: notices travel up the ownership tree.
func TestNoticesTravelUpTheOwnershipTree(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	top, _ := activeItem(t, f, repo, "Top")
	startAgent(t, f, top.Id)
	asTop := accessRuntimeClients(t, f, top.Id)
	start := func(clients *apitransport.Clients, title, prompt string) string {
		t.Helper()
		created, err := clients.Lifecycle.CreateAndStartItem(t.Context(), accessAsCLI(&v1.CreateAndStartItemRequest{Item: &v1.CreateItemRequest{RepositoryId: repo, Title: title}, Start: &v1.StartOptions{Prompt: prompt, Mode: v1.AgentMode_AGENT_MODE_HEADLESS}}))
		if err != nil {
			t.Fatal(err)
		}
		return created.Msg.Item.Id
	}
	notices := func(item string) []string {
		var out []string
		for _, m := range call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: item}).Messages {
			if text := messageText(m); m.Role == v1.MessageRole_MESSAGE_ROLE_USER && strings.HasPrefix(text, "wi notice:") {
				out = append(out, text)
			}
		}
		return out
	}
	middle := start(asTop, "Middle", "split the work")
	eventually(t, "the top's notice of the middle's first turn", func() bool { return len(notices(top.Id)) == 1 })
	apitest.WaitIdle(t, f.Clients, middle)
	apitest.WaitIdle(t, f.Clients, top.Id)

	asMiddle := accessRuntimeClients(t, f, middle)
	accessSend(t, asMiddle, &v1.SendMessageRequest{ItemId: top.Id, Text: "a question for my user"})
	apitest.WaitIdle(t, f.Clients, top.Id)

	// The bottom's turn ends: the middle hears, and the middle's turn
	// answering that notice is reported to the top, its owner.
	before := len(notices(top.Id))
	bottom := start(asMiddle, "Bottom", "do a part")
	eventually(t, "the middle's notice of the bottom's turn", func() bool {
		for _, notice := range notices(middle) {
			if strings.Contains(notice, bottom) {
				return true
			}
		}
		return false
	})
	eventually(t, "the top's notice of the middle's turn answering it", func() bool {
		got := notices(top.Id)
		return len(got) > before && strings.Contains(got[len(got)-1], middle)
	})
	apitest.WaitIdle(t, f.Clients, bottom)
	apitest.WaitIdle(t, f.Clients, middle)
	apitest.WaitIdle(t, f.Clients, top.Id)

	// The bottom messages its owner: the middle's turn answers the bottom,
	// and the top, the middle's owner, hears of it too.
	before = len(notices(top.Id))
	accessSend(t, accessRuntimeClients(t, f, bottom), &v1.SendMessageRequest{ItemId: middle, Text: "my part is done"})
	eventually(t, "the top's notice of the middle's turn its delegation asked for", func() bool {
		got := notices(top.Id)
		return len(got) > before && strings.Contains(got[len(got)-1], middle) && strings.Contains(got[len(got)-1], "my part is done")
	})
}

// A delegation's long turn, whose own steps fill whole pages of its history,
// still ends with a notice to the item that asked for it: the prompt that
// started the turn is found pages back.
func TestLongTurnsStillNoticeTheAsker(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	owner, _ := activeItem(t, f, repo, "Owner")
	startAgent(t, f, owner.Id)
	created, err := accessRuntimeClients(t, f, owner.Id).Lifecycle.CreateAndStartItem(t.Context(), accessAsCLI(&v1.CreateAndStartItemRequest{Item: &v1.CreateItemRequest{RepositoryId: repo, Title: "Long"}, Start: &v1.StartOptions{Prompt: "long turn 1200", Mode: v1.AgentMode_AGENT_MODE_HEADLESS}}))
	if err != nil {
		t.Fatal(err)
	}
	delegation := created.Msg.Item.Id
	eventually(t, "the owner's notice of the delegation's long turn", func() bool {
		// The notice quotes the prompt, so the owner's fake agent takes a
		// long turn of its own on it: the notice is pages back at once.
		request := &v1.GetHistoryRequest{ItemId: owner.Id}
		for {
			history := call(t, f.Clients.Agents.GetHistory, request)
			for _, m := range history.Messages {
				if text := messageText(m); m.Role == v1.MessageRole_MESSAGE_ROLE_USER && strings.HasPrefix(text, "wi notice:") && strings.Contains(text, delegation) {
					return true
				}
			}
			if history.NextBefore == "" {
				return false
			}
			request = &v1.GetHistoryRequest{ItemId: owner.Id, LeafId: history.LeafId, Before: history.NextBefore}
		}
	})
	// Let both turns finish, so stopping the agents at cleanup does not race
	// a long turn under load.
	apitest.WaitIdle(t, f.Clients, delegation)
	apitest.WaitIdle(t, f.Clients, owner.Id)
}

// A notice held because its receiver looked busy reaches it once it is
// idle, without waiting for the sweep: the receiver may settle between being
// seen busy and the notice being held, when its own settle finds nothing to
// deliver.
func TestNoticesHeldAsTheReceiverSettlesAreDelivered(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	top, _ := activeItem(t, f, repo, "Top")
	startAgent(t, f, top.Id)
	child, _ := activeItem(t, f, repo, "Child")
	apitest.WaitIdle(t, f.Clients, top.Id)
	if err := f.API().HoldTurnNotice(t.Context(), top.Id, child.Id); err != nil {
		t.Fatal(err)
	}
	// Well within the sweep (30 seconds), which would otherwise deliver it:
	// the recheck sends it at once.
	delivered := func() bool {
		for _, m := range call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: top.Id}).Messages {
			if m.Role == v1.MessageRole_MESSAGE_ROLE_USER && strings.HasPrefix(messageText(m), "wi notice:") && strings.Contains(messageText(m), child.Id) {
				return true
			}
		}
		return false
	}
	for deadline := time.Now().Add(10 * time.Second); !delivered(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the held notice waited for the sweep")
		}
	}
	if held := f.API().HeldNotices(top.Id); held != 0 {
		t.Fatalf("%d notices still held after delivery", held)
	}
}

// A turn is answered to who asked for it, even when the next prompt, another's,
// is in the conversation before its end is handled.
func TestATurnsAskerIsNotTheNextTurns(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	top, _ := activeItem(t, f, repo, "Top")
	startAgent(t, f, top.Id)
	created, err := accessRuntimeClients(t, f, top.Id).Lifecycle.CreateAndStartItem(t.Context(), accessAsCLI(&v1.CreateAndStartItemRequest{Item: &v1.CreateItemRequest{RepositoryId: repo, Title: "Child"}, Start: &v1.StartOptions{Prompt: "first", Mode: v1.AgentMode_AGENT_MODE_HEADLESS}}))
	if err != nil {
		t.Fatal(err)
	}
	child := created.Msg.Item.Id
	asker := func(at time.Time) string { return f.API().TurnAsker(t.Context(), child, at) }
	eventually(t, "the first prompt", func() bool { return asker(time.Now()) == top.Id })
	apitest.WaitIdle(t, f.Clients, child)
	ended := time.Now()
	call(t, f.Clients.Agents.SendMessage, &v1.SendMessageRequest{ItemId: child, Text: "second"})
	eventually(t, "the second prompt", func() bool { return asker(time.Now()) == "" })
	if got := asker(ended); got != top.Id {
		t.Fatalf("the first turn was asked by %q", got)
	}
	apitest.WaitIdle(t, f.Clients, child)
}

// A notice for a busy agent waits until it settles, and is then written
// from what is true: one per answering item, the newest, saying how many
// turns it covers, none for an item that closed meanwhile, and never an
// earlier turn's reply for a turn that gave none.
func TestNoticesWaitForTheAskerAndStayCurrent(t *testing.T) {
	t.Parallel()
	f := apitest.New(t, apitest.WithAgents())
	repo := f.Repository(t, "test")
	top, _ := activeItem(t, f, repo, "Top")
	startAgent(t, f, top.Id)
	asTop := accessRuntimeClients(t, f, top.Id)
	start := func(title, prompt string) string {
		t.Helper()
		created, err := asTop.Lifecycle.CreateAndStartItem(t.Context(), accessAsCLI(&v1.CreateAndStartItemRequest{Item: &v1.CreateItemRequest{RepositoryId: repo, Title: title}, Start: &v1.StartOptions{Prompt: prompt, Mode: v1.AgentMode_AGENT_MODE_HEADLESS}}))
		if err != nil {
			t.Fatal(err)
		}
		return created.Msg.Item.Id
	}
	notices := func() []string {
		var out []string
		for _, m := range call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: top.Id}).Messages {
			if text := messageText(m); m.Role == v1.MessageRole_MESSAGE_ROLE_USER && strings.HasPrefix(text, "wi notice") {
				out = append(out, text)
			}
		}
		return out
	}
	child := start("Child", "first")
	eventually(t, "the first notice", func() bool { return len(notices()) == 1 })
	apitest.WaitIdle(t, f.Clients, top.Id)
	apitest.WaitIdle(t, f.Clients, child)

	// A turn that gives no reply says so, rather than quoting the last one.
	accessSend(t, asTop, &v1.SendMessageRequest{ItemId: child, Text: "hold on"})
	eventually(t, "the child at work", func() bool {
		return call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: child}).Agent.Status == v1.AgentStatus_AGENT_STATUS_BUSY
	})
	if _, err := f.Clients.Agents.AbortTurn(t.Context(), accessAsCLI(&v1.AbortTurnRequest{ItemId: child})); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the aborted turn's notice", func() bool { return len(notices()) == 2 })
	if got := notices()[1]; !strings.Contains(got, "It did not reply") || strings.Contains(got, "Echo: first") {
		t.Fatalf("the aborted turn's notice: %s", got)
	}
	apitest.WaitIdle(t, f.Clients, top.Id)
	apitest.WaitIdle(t, f.Clients, child)

	// The top is busy: notices wait.
	other := start("Other", "second")
	eventually(t, "the other's notice", func() bool { return len(notices()) == 3 })
	apitest.WaitIdle(t, f.Clients, top.Id)
	apitest.WaitIdle(t, f.Clients, other)
	if _, err := f.Clients.Agents.SendMessage(t.Context(), accessAsCLI(&v1.SendMessageRequest{ItemId: top.Id, Text: "hold this"})); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the top at work", func() bool {
		return call(t, f.Clients.Agents.GetAgent, &v1.GetAgentRequest{ItemId: top.Id}).Agent.Status == v1.AgentStatus_AGENT_STATUS_BUSY
	})
	replied := func(item, text string) {
		t.Helper()
		eventually(t, "the reply "+text, func() bool {
			messages := call(t, f.Clients.Agents.GetHistory, &v1.GetHistoryRequest{ItemId: item}).Messages
			return len(messages) > 0 && messageText(messages[len(messages)-1]) == "Echo: "+text
		})
		apitest.WaitIdle(t, f.Clients, item)
	}
	for _, text := range []string{"one", "two"} {
		accessSend(t, asTop, &v1.SendMessageRequest{ItemId: child, Text: text})
		replied(child, text)
	}
	accessSend(t, asTop, &v1.SendMessageRequest{ItemId: other, Text: "three"})
	replied(other, "three")
	call(t, f.Clients.Lifecycle.CloseItem, &v1.CloseItemRequest{ItemId: other, Resolution: v1.Resolution_RESOLUTION_ABANDONED})
	eventually(t, "the other closed", func() bool {
		return call(t, f.Clients.Items.GetItem, &v1.GetItemRequest{ItemId: other}).Item.State == v1.ItemState_ITEM_STATE_CLOSED
	})
	if got := notices(); len(got) != 3 {
		t.Fatalf("notices reached a busy agent: %q", got[3:])
	}

	// It settles: one notice, the child's newest, and none from the
	// closed item.
	if _, err := f.Clients.Agents.AbortTurn(t.Context(), accessAsCLI(&v1.AbortTurnRequest{ItemId: top.Id})); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the held notice", func() bool { return len(notices()) == 4 })
	time.Sleep(500 * time.Millisecond)
	got := notices()
	if len(got) != 4 || !strings.Contains(got[3], "the latest of 2 turns") || !strings.Contains(got[3], "Echo: two") || !strings.Contains(got[3], child) {
		t.Fatalf("held notices: %q", got[3:])
	}
}

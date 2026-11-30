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
	call(t, f.Clients.Items.GrantAccess, &v1.GrantAccessRequest{Subject: "item:" + asker.Id, OnItemId: answerer.Id, Level: v1.AccessLevel_ACCESS_LEVEL_MESSAGE})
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
}

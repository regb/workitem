package coordinator

import (
	"errors"
	"testing"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

// Accounts are kept with a revision; a change from an older read, a
// malformed account or credential, or a change of an absent account is
// refused, and nothing is written.
func TestAccountsChangeAtomically(t *testing.T) {
	db, _ := itemDatabase(t)
	empty, err := db.Accounts()
	if err != nil || len(empty.Accounts) != 0 || empty.Revision != 0 {
		t.Fatal(empty, err)
	}
	second := model.Account{Provider: "claude", Name: "second", Label: "Second"}
	put, err := db.ChangeAccount(ChangeAccountCommand{Put: &second})
	if err != nil || put.Revision != 1 || len(put.Accounts) != 1 {
		t.Fatal(put, err)
	}
	stale := uint64(0)
	if _, err := db.ChangeAccount(ChangeAccountCommand{ExpectedRevision: &stale, Remove: "claude/second"}); !errors.Is(err, apperr.Stale) {
		t.Fatalf("stale change: %v", err)
	}
	for _, bad := range []ChangeAccountCommand{
		{},
		{Put: &model.Account{Provider: "Claude", Name: "x"}},
		{Put: &model.Account{Provider: "claude", Name: "../x"}},
		{Account: "claude/second", SetCredential: &model.AccountCredential{Placement: "local", Kind: "password"}},
		{Account: "claude/second", SetCredential: &model.AccountCredential{Placement: "local", Kind: model.CredentialToken, Secret: "../escape"}},
		{Account: "claude/second", SetCredential: &model.AccountCredential{Placement: "local", Kind: model.CredentialConfigDir, ConfigDir: "relative"}},
		{Account: "claude/second", SetCredential: &model.AccountCredential{Placement: "local", Kind: model.CredentialNative, Secret: "named"}},
		{Account: "claude/absent", SetCredential: &model.AccountCredential{Placement: "local", Kind: model.CredentialNative}},
		{Account: "claude/second", RemoveCredential: "local"},
		{Remove: "claude/absent"},
	} {
		if _, err := db.ChangeAccount(bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	set, err := db.ChangeAccount(ChangeAccountCommand{Account: "claude/second", SetCredential: &model.AccountCredential{Placement: "local", Kind: model.CredentialToken, Secret: "acct-claude-second-local", Owned: true}})
	if err != nil || set.Revision != 2 {
		t.Fatal(set, err)
	}
	// One credential per placement: a second replaces the first.
	set, err = db.ChangeAccount(ChangeAccountCommand{Account: "claude/second", SetCredential: &model.AccountCredential{Placement: "local", Kind: model.CredentialNative}})
	if err != nil {
		t.Fatal(err)
	}
	account, _ := set.Find("claude/second")
	if len(account.Credentials) != 1 || account.Credentials[0].Kind != model.CredentialNative || account.Label != "Second" {
		t.Fatalf("account: %+v", account)
	}
	// Putting it again changes its label, not its credentials.
	relabelled := model.Account{Provider: "claude", Name: "second", Label: "Other"}
	put, err = db.ChangeAccount(ChangeAccountCommand{Put: &relabelled})
	if err != nil {
		t.Fatal(err)
	}
	if account, _ := put.Find("claude/second"); account.Label != "Other" || len(account.Credentials) != 1 {
		t.Fatalf("relabelled: %+v", account)
	}
	if _, err := db.ChangeAccount(ChangeAccountCommand{Remove: "claude/second"}); err != nil {
		t.Fatal(err)
	}
	if final, err := db.Accounts(); err != nil || len(final.Accounts) != 0 || final.Revision != 5 {
		t.Fatal(final, err)
	}
}

// A malformed record fails to read rather than reading as no accounts.
func TestMalformedAccountsFailToRead(t *testing.T) {
	db, _ := itemDatabase(t)
	if err := db.db.Update(func(tx *bolt.Tx) error {
		bucket, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(AccountsProjection))
		if err != nil {
			return err
		}
		return bucket.Put([]byte(accountsKey), []byte("{not json"))
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Accounts(); err == nil {
		t.Fatal("read a malformed record")
	}
}

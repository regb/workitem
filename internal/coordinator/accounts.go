package coordinator

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/regb/workitem/internal/apperr"
	"github.com/regb/workitem/internal/model"
	bolt "go.etcd.io/bbolt"
)

const (
	AccountsProjection  = "accounts"
	MethodAccounts      = "accounts"
	MethodChangeAccount = "account_change"
	accountsKey         = "accounts"
	maxAccountsBytes    = 1 << 20
)

// ChangeAccountCommand changes the accounts: Put adds one or replaces its
// label, Remove deletes one, SetCredential sets one account's credential on
// a placement for a driver, and RemoveCredential removes the one on a
// placement for RemoveCredentialDriver. Account names its target for every
// change but Put.
type ChangeAccountCommand struct {
	ExpectedRevision       *uint64                  `json:"expected_revision,omitempty"`
	Put                    *model.Account           `json:"put,omitempty"`
	Remove                 string                   `json:"remove,omitempty"`
	Account                string                   `json:"account,omitempty"`
	SetCredential          *model.AccountCredential `json:"set_credential,omitempty"`
	RemoveCredential       string                   `json:"remove_credential,omitempty"`
	RemoveCredentialDriver string                   `json:"remove_credential_driver,omitempty"`
	Actor                  string                   `json:"actor,omitempty"`
}

func (c *Client) Accounts(ctx context.Context) (model.Accounts, error) {
	var result model.Accounts
	err := c.Call(ctx, MethodAccounts, struct{}{}, &result)
	return result, err
}

func (c *Client) ChangeAccount(ctx context.Context, command ChangeAccountCommand) (model.Accounts, error) {
	var result model.Accounts
	err := c.Call(ctx, MethodChangeAccount, command, &result)
	return result, err
}

func readAccountsTx(tx *bolt.Tx) (model.Accounts, error) {
	record := model.Accounts{Accounts: []model.Account{}}
	bucket := tx.Bucket(bucketProjections).Bucket([]byte(AccountsProjection))
	if bucket == nil {
		return record, nil
	}
	raw := bucket.Get([]byte(accountsKey))
	if raw == nil {
		return record, nil
	}
	if err := json.Unmarshal(raw, &record); err != nil {
		return record, fmt.Errorf("decode accounts: %w", err)
	}
	if record.Accounts == nil {
		record.Accounts = []model.Account{}
	}
	return record, nil
}

func (d *Database) Accounts() (model.Accounts, error) {
	var result model.Accounts
	err := d.db.View(func(tx *bolt.Tx) (err error) {
		result, err = readAccountsTx(tx)
		return err
	})
	return result, err
}

// ChangeAccount applies one change and records which account changed and
// how, never a credential's value: the record holds none.
func (d *Database) ChangeAccount(command ChangeAccountCommand) (model.Accounts, error) {
	changes := 0
	for _, set := range []bool{command.Put != nil, command.Remove != "", command.SetCredential != nil, command.RemoveCredential != ""} {
		if set {
			changes++
		}
	}
	if changes != 1 {
		return model.Accounts{}, apperr.Invalidf("an account change adds one, removes one, or sets or removes a credential")
	}
	if command.Put != nil {
		if err := command.Put.Validate(); err != nil {
			return model.Accounts{}, apperr.Invalidf("%s", err.Error())
		}
	}
	if command.SetCredential != nil {
		if err := command.SetCredential.Validate(); err != nil {
			return model.Accounts{}, apperr.Invalidf("%s", err.Error())
		}
	}
	var result model.Accounts
	err := d.updateNotify(func(tx *bolt.Tx) error {
		accounts, err := readAccountsTx(tx)
		if err != nil {
			return err
		}
		if command.ExpectedRevision != nil && *command.ExpectedRevision != accounts.Revision {
			return apperr.Stalef("the accounts changed since they were read; reload and try again")
		}
		find := func(id string) (int, error) {
			at := slices.IndexFunc(accounts.Accounts, func(a model.Account) bool { return a.ID() == id })
			if at < 0 {
				return at, apperr.NotFoundf("no account %s", id)
			}
			return at, nil
		}
		name, action, placement, driver := "", "", "", ""
		switch {
		case command.Put != nil:
			name, action = command.Put.ID(), "put"
			at := slices.IndexFunc(accounts.Accounts, func(a model.Account) bool { return a.ID() == name })
			if at >= 0 {
				accounts.Accounts[at].Label = command.Put.Label
			} else {
				if len(accounts.Accounts) >= model.MaxAccounts {
					return apperr.Exhaustedf("at most %d accounts", model.MaxAccounts)
				}
				account := *command.Put
				account.Credentials = nil
				accounts.Accounts = append(accounts.Accounts, account)
			}
		case command.Remove != "":
			name, action = command.Remove, "remove"
			at, err := find(name)
			if err != nil {
				return err
			}
			accounts.Accounts = slices.Delete(accounts.Accounts, at, at+1)
		case command.SetCredential != nil:
			name, action, placement, driver = command.Account, "set_credential", command.SetCredential.Placement, command.SetCredential.Driver
			at, err := find(name)
			if err != nil {
				return err
			}
			account := &accounts.Accounts[at]
			credential := *command.SetCredential
			if i := slices.IndexFunc(account.Credentials, func(c model.AccountCredential) bool { return c.Placement == placement && c.Driver == driver }); i >= 0 {
				account.Credentials[i] = credential
			} else {
				if len(account.Credentials) >= model.MaxAccountCredentials {
					return apperr.Exhaustedf("account %s has at most %d credentials", name, model.MaxAccountCredentials)
				}
				account.Credentials = append(account.Credentials, credential)
			}
			slices.SortFunc(account.Credentials, func(a, b model.AccountCredential) int {
				switch {
				case a.Placement < b.Placement:
					return -1
				case a.Placement > b.Placement:
					return 1
				}
				return strings.Compare(a.Driver, b.Driver)
			})
		default:
			name, action, placement, driver = command.Account, "remove_credential", command.RemoveCredential, command.RemoveCredentialDriver
			at, err := find(name)
			if err != nil {
				return err
			}
			account := &accounts.Accounts[at]
			before := len(account.Credentials)
			account.Credentials = slices.DeleteFunc(account.Credentials, func(c model.AccountCredential) bool { return c.Placement == placement && c.Driver == driver })
			if len(account.Credentials) == before {
				return apperr.NotFoundf("account %s has no credential on placement %s", name, placement)
			}
		}
		accounts.Revision++
		data, err := json.Marshal(accounts)
		if err != nil {
			return err
		}
		if len(data) > maxAccountsBytes {
			return apperr.Exhaustedf("accounts exceed 1 MiB")
		}
		bucket, err := tx.Bucket(bucketProjections).CreateBucketIfNotExists([]byte(AccountsProjection))
		if err != nil {
			return err
		}
		if err := bucket.Put([]byte(accountsKey), data); err != nil {
			return err
		}
		result = accounts
		actor := command.Actor
		if !model.ValidPrincipal(actor) {
			actor = model.OperatorUser
		}
		event := map[string]any{"account": name, "change": action, "revision": accounts.Revision}
		if placement != "" {
			event["placement"] = placement
		}
		if driver != "" {
			event["driver"] = driver
		}
		if command.SetCredential != nil {
			event["kind"] = command.SetCredential.Kind
		}
		payload, _ := json.Marshal(event)
		_, err = appendDomainEventTx(tx, DomainEvent{ID: fmt.Sprintf("accounts-%d", accounts.Revision), Type: "account.changed", Timestamp: time.Now().UTC(), Actor: actor, Payload: payload})
		return err
	})
	return result, err
}

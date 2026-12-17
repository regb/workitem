package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	v1 "github.com/regb/workitem/gen/wi/core/v1"
)

const accountUsageText = "usage: wi account list | wi account add ACCOUNT [--label LABEL] | wi account remove ACCOUNT | wi account login ACCOUNT --place PLACEMENT [--driver DRIVER] [--secret NAME | --config-dir DIR | --native | --login | --login-file FILE] | wi account logout ACCOUNT --place PLACEMENT [--driver DRIVER] | wi account usage [ACCOUNT] [--refresh]"

// rpcAccount manages provider accounts. A token is read from standard
// input, never from the command line, where other processes could read it.
func rpcAccount(ctx context.Context, args []string, cfg Config, jsonOut bool) error {
	usage := usageErr{errors.New(accountUsageText)}
	if len(args) == 0 {
		args = []string{"list"}
	}
	action, args := args[0], args[1:]
	switch action {
	case "list", "ls":
		if len(args) != 0 {
			return usage
		}
		value, err := cfg.API.Accounts.ListAccounts(ctx, rpcRequest(cfg, &v1.ListAccountsRequest{}))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, jsonOut, value.Msg)
		}
		return renderAccounts(cfg, value.Msg.Accounts)
	case "add", "put":
		fs := newFlagSet("account "+action, cfg.Stderr)
		label := fs.String("label", "", "label")
		if err := rpcParse(fs, args); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return usage
		}
		value, err := cfg.API.Accounts.PutAccount(ctx, rpcRequest(cfg, &v1.PutAccountRequest{Account: fs.Arg(0), Label: *label}))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, jsonOut, value.Msg)
		}
		_, err = fmt.Fprintf(cfg.Stdout, "account %s saved\n", value.Msg.Account.GetName())
		return err
	case "remove", "rm", "delete":
		if len(args) != 1 {
			return usage
		}
		value, err := cfg.API.Accounts.DeleteAccount(ctx, rpcRequest(cfg, &v1.DeleteAccountRequest{Account: args[0]}))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, jsonOut, value.Msg)
		}
		_, err = fmt.Fprintf(cfg.Stdout, "account %s removed\n", args[0])
		return err
	case "login":
		fs := newFlagSet("account login", cfg.Stderr)
		place := fs.String("place", "", "placement profile")
		driver := fs.String("driver", "", "the agent driver the credential is for")
		secret := fs.String("secret", "", "bind a stored secret")
		configDir := fs.String("config-dir", "", "host configuration directory")
		native := fs.Bool("native", false, "use the login the agent finds where it runs")
		signIn := fs.Bool("login", false, "sign in once for the placement, with the agent's own login")
		loginFile := fs.String("login-file", "", "keep a login file the agent wrote")
		if err := rpcParse(fs, args); err != nil {
			return err
		}
		if fs.NArg() != 1 || *place == "" {
			return usage
		}
		chosen := 0
		for _, set := range []bool{*secret != "", *configDir != "", *native, *signIn || *loginFile != ""} {
			if set {
				chosen++
			}
		}
		if chosen > 1 {
			return usageErr{errors.New("give one of --secret, --config-dir, --native and --login, or a token on standard input")}
		}
		request := &v1.SetAccountCredentialRequest{Account: fs.Arg(0), Placement: *place, Driver: *driver}
		var token []byte
		switch {
		case *signIn || *loginFile != "":
			content, signedIn, err := accountLoginContent(ctx, cfg, fs.Arg(0), *driver, *loginFile)
			if err != nil {
				return err
			}
			if request.Driver == "" {
				request.Driver = signedIn
			}
			token = content
			request.Credential = &v1.SetAccountCredentialRequest_Login{Login: &v1.LoginCredential{Content: content}}
		case *secret != "":
			request.Credential = &v1.SetAccountCredentialRequest_Secret{Secret: *secret}
		case *configDir != "":
			dir := *configDir
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(cfg.CWD, dir)
			}
			request.Credential = &v1.SetAccountCredentialRequest_ConfigDir{ConfigDir: filepath.Clean(dir)}
		case *native:
			request.Credential = &v1.SetAccountCredentialRequest_Native{Native: true}
		default:
			value, err := readSecretValue(cfg)
			if err != nil {
				return err
			}
			token = value
			request.Credential = &v1.SetAccountCredentialRequest_Token{Token: token}
		}
		value, err := cfg.API.Accounts.SetAccountCredential(ctx, rpcRequest(cfg, request))
		clear(token)
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, jsonOut, value.Msg)
		}
		_, err = fmt.Fprintf(cfg.Stdout, "account %s logs in on placement %s%s\n", value.Msg.Account.GetName(), *place, forDriver(request.Driver))
		return err
	case "logout":
		fs := newFlagSet("account logout", cfg.Stderr)
		place := fs.String("place", "", "placement profile")
		driver := fs.String("driver", "", "the agent driver the credential is for")
		if err := rpcParse(fs, args); err != nil {
			return err
		}
		if fs.NArg() != 1 || *place == "" {
			return usage
		}
		value, err := cfg.API.Accounts.DeleteAccountCredential(ctx, rpcRequest(cfg, &v1.DeleteAccountCredentialRequest{Account: fs.Arg(0), Placement: *place, Driver: *driver}))
		if err != nil {
			return err
		}
		if jsonOut {
			return rpcEmit(cfg, jsonOut, value.Msg)
		}
		_, err = fmt.Fprintf(cfg.Stdout, "account %s has no credential on placement %s%s\n", fs.Arg(0), *place, forDriver(*driver))
		return err
	case "usage":
		fs := newFlagSet("account usage", cfg.Stderr)
		refresh := fs.Bool("refresh", false, "ask the providers again")
		if err := rpcParse(fs, args); err != nil {
			return err
		}
		if fs.NArg() > 1 {
			return usage
		}
		value, err := cfg.API.System.GetUsage(ctx, rpcRequest(cfg, &v1.GetUsageRequest{Refresh: *refresh, Wait: true}))
		if err != nil {
			return err
		}
		quotas := []*v1.UsageQuota{}
		for _, quota := range value.Msg.Quotas {
			if quota.AccountName != "" && (fs.NArg() == 0 || quota.AccountName == fs.Arg(0)) {
				quotas = append(quotas, quota)
			}
		}
		if jsonOut {
			return rpcEmit(cfg, jsonOut, &v1.GetUsageResponse{Enabled: value.Msg.Enabled, Quotas: quotas, CheckedAt: value.Msg.CheckedAt, Error: value.Msg.Error})
		}
		if !value.Msg.Enabled {
			_, err := fmt.Fprintln(cfg.Stdout, "the usage plugin is not enabled: enable it with [plugins.usage] enabled = true")
			return err
		}
		if value.Msg.Error != "" {
			fmt.Fprintf(cfg.Stderr, "warning: %s\n", value.Msg.Error)
		}
		if len(quotas) == 0 {
			_, err := fmt.Fprintln(cfg.Stdout, "no account usage")
			return err
		}
		for _, quota := range quotas {
			fmt.Fprintf(cfg.Stdout, "%s\t%s\n", quota.AccountName, quotaText(quota, time.Now()))
		}
		return nil
	}
	return usageErr{fmt.Errorf("unknown account command %q", action)}
}

var credentialKindNames = map[v1.AccountCredentialKind]string{
	v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_NATIVE:     "native",
	v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_TOKEN:      "token",
	v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_CONFIG_DIR: "config-dir",
	v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_LOGIN:      "login",
}

// renderAccounts lists accounts with their credentials by placement and the
// profiles that use them, and warns of tokens not set or old.
func renderAccounts(cfg Config, accounts []*v1.Account) error {
	if len(accounts) == 0 {
		_, err := fmt.Fprintln(cfg.Stdout, "no accounts")
		return err
	}
	for _, account := range accounts {
		name := account.Name
		if account.Label != "" {
			name += " (" + account.Label + ")"
		}
		profiles := "no profiles"
		if len(account.Profiles) > 0 {
			profiles = "profiles " + strings.Join(account.Profiles, ", ")
		}
		if len(account.Drivers) > 0 {
			profiles = "for " + strings.Join(account.Drivers, ", ") + "; " + profiles
		}
		fmt.Fprintf(cfg.Stdout, "%s\t%s\n", name, profiles)
		if len(account.Credentials) == 0 {
			fmt.Fprintln(cfg.Stdout, "  no credentials: wi account login "+account.Name+" --place PLACEMENT")
		}
		for _, c := range account.Credentials {
			detail := credentialKindNames[c.Kind]
			switch {
			case c.Secret != "":
				detail += " (secret " + c.Secret + ")"
			case c.ConfigDir != "":
				detail += " " + c.ConfigDir
			case c.LoginDir != "":
				detail += " " + c.LoginDir
			}
			driver := c.Driver
			if driver == "" {
				driver = "any"
				if len(account.Drivers) == 1 {
					driver = account.Drivers[0]
				}
			}
			fmt.Fprintf(cfg.Stdout, "  %s\t%s\t%s\n", c.Placement, driver, detail)
		}
	}
	for _, account := range accounts {
		for _, c := range account.Credentials {
			place := c.Placement
			if c.Driver != "" {
				place += " --driver " + c.Driver
			}
			switch {
			case c.Secret != "" && !c.SecretSet:
				fmt.Fprintf(cfg.Stderr, "warning: account %s's token on placement %s (secret %s) is not set: run wi account login %s --place %s\n", account.Name, c.Placement, c.Secret, account.Name, place)
			case c.Kind == v1.AccountCredentialKind_ACCOUNT_CREDENTIAL_KIND_LOGIN && !c.LoginSet:
				fmt.Fprintf(cfg.Stderr, "warning: account %s has no login on placement %s yet: run wi account login %s --place %s --login\n", account.Name, c.Placement, account.Name, place)
			case c.Old:
				fmt.Fprintf(cfg.Stderr, "warning: account %s's token on placement %s was set more than eleven months ago; a setup-token lasts a year: replace it with wi account login %s --place %s\n", account.Name, c.Placement, account.Name, place)
			}
		}
	}
	return nil
}

// quotaText is one line on a quota: its windows' remaining percentages and
// resets, or why it is unknown.
func quotaText(quota *v1.UsageQuota, now time.Time) string {
	if quota.ErrorCode != "" {
		return "unknown: " + quota.ErrorMessage
	}
	parts := []string{}
	for _, window := range quota.Windows {
		text := window.Id
		if window.RemainingPercent != nil {
			text += fmt.Sprintf(" %.0f%% left", *window.RemainingPercent)
		} else {
			text += " unknown"
		}
		if window.ResetsAt != nil {
			text += ", resets " + window.ResetsAt.AsTime().Local().Format("2006-01-02 15:04")
		}
		parts = append(parts, text)
	}
	if len(parts) == 0 {
		parts = append(parts, "no windows reported")
	}
	text := strings.Join(parts, "; ")
	if quota.Stale {
		text += " (stale)"
	}
	if quota.IncludedUsageAllowed != nil && !*quota.IncludedUsageAllowed {
		text += " (included usage exhausted)"
	}
	return text
}

// accountSignIn is how a provider's agent signs in, run on the client: the
// command, the variable that names the directory it saves its login in,
// and the login file it writes there.
type accountSignIn struct {
	command  []string
	variable string
	file     string
}

// accountSignIns are the sign-ins wi runs, by provider and driver.
var accountSignIns = map[string]map[string]accountSignIn{
	// Pi's device-code sign-in to ChatGPT, saved in auth.json.
	"chatgpt": {"pi": {command: []string{"pi", "auth", "login", "openai-codex", "--no-browser"}, variable: "PI_CODING_AGENT_DIR", file: "auth.json"}},
}

func forDriver(driver string) string {
	if driver == "" {
		return ""
	}
	return " for " + driver
}

// maxLoginFile bounds a login file the client sends.
const maxLoginFile = 64 << 10

// accountLoginContent is the login file to send for an account: the file
// given, or the one its agent's sign-in writes in a private temporary
// directory, which is removed after. The daemon keeps it; the client
// keeps no copy. It names the driver whose sign-in it ran.
func accountLoginContent(ctx context.Context, cfg Config, account, driver, file string) ([]byte, string, error) {
	if file != "" {
		if !filepath.IsAbs(file) {
			file = filepath.Join(cfg.CWD, file)
		}
		content, err := readLoginFile(file)
		return content, "", err
	}
	provider, _, _ := strings.Cut(account, "/")
	signIns := accountSignIns[provider]
	if driver == "" && len(signIns) == 1 {
		for name := range signIns {
			driver = name
		}
	}
	signIn, ok := signIns[driver]
	if !ok {
		return nil, "", usageErr{fmt.Errorf("wi cannot run a sign-in for %s accounts%s: give the login file the agent wrote with --login-file FILE", provider, forDriver(driver))}
	}
	dir, err := os.MkdirTemp("", "wi-account-login-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(dir)
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, "", err
	}
	fmt.Fprintf(cfg.Stderr, "Signing in for %s with %s; wi keeps the login for the placement.\n", account, strings.Join(signIn.command, " "))
	command := exec.CommandContext(ctx, signIn.command[0], signIn.command[1:]...)
	command.Env = append(os.Environ(), signIn.variable+"="+dir)
	command.Dir = dir
	command.Stdin, command.Stdout, command.Stderr = cfg.Stdin, cfg.Stderr, cfg.Stderr
	if err := command.Run(); err != nil {
		return nil, "", fmt.Errorf("sign in with %s: %w", signIn.command[0], err)
	}
	content, err := readLoginFile(filepath.Join(dir, signIn.file))
	return content, driver, err
}

func readLoginFile(path string) ([]byte, error) {
	in, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read the login file: %w", err)
	}
	defer in.Close()
	content, err := io.ReadAll(io.LimitReader(in, maxLoginFile+1))
	if err != nil {
		return nil, fmt.Errorf("read the login file: %w", err)
	}
	if len(content) > maxLoginFile {
		return nil, usageErr{fmt.Errorf("the login file is more than %d KiB", maxLoginFile>>10)}
	}
	return content, nil
}

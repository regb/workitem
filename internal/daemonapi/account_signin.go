package daemonapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/regb/workitem/gen/wi/core/v1"
	"github.com/regb/workitem/internal/accountlogin"
	"github.com/regb/workitem/internal/accountsignin"
	"github.com/regb/workitem/internal/agentdriver"
	"github.com/regb/workitem/internal/model"
)

// A sign-in runs an agent's own sign-in command on the daemon's host for a
// person who finishes it in their browser, wherever that is: the page
// shows the link and device code the command prints, and passes back the
// code a provider's page gives. wi keeps the resulting login as the
// account's credential through SetAccountCredential, as its starter. The
// command's output can hold credentials: it stays in memory, and only the
// link, the device code and the state leave the daemon.

const (
	// signInLifetime bounds a sign-in: device codes last 15 minutes.
	signInLifetime = 10 * time.Minute
	// signInWait bounds a GetAccountSignIn that waits for a change.
	signInWait = 20 * time.Second
	// maxSignIns bounds the sign-ins kept at once, ended ones included.
	maxSignIns = 32
	// signInKept is how long an ended sign-in stays readable.
	signInKept = 10 * time.Minute
	// maxSignInCode bounds a code answered.
	maxSignInCode = 4096
)

// signIns are the daemon's sign-ins, by ID.
type signIns struct {
	mu    sync.Mutex
	flows map[string]*signInFlow
}

// signInFlow is one sign-in.
type signInFlow struct {
	id, owner               string
	account, provider, name string
	placement, driver       string
	method                  v1.AccountSignInMethod
	expires                 time.Time
	mu                      sync.Mutex
	state                   v1.AccountSignInState
	url, userCode, message  string
	acceptsCode             bool
	version                 uint64
	after                   *v1.Account
	ended                   time.Time
	changed                 chan struct{}
	answers                 chan string
	cancel                  context.CancelFunc
}

func (f *signInFlow) view() *v1.AccountSignIn {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &v1.AccountSignIn{Id: f.id, Account: f.account, Placement: f.placement, Driver: f.driver, Method: f.method, State: f.state, Url: f.url, UserCode: f.userCode, AcceptsCode: f.acceptsCode, Message: f.message, Version: f.version, ExpiresAt: stamp(f.expires), AccountAfter: f.after}
}

// update changes the flow and wakes its readers.
func (f *signInFlow) update(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.terminal() {
		return
	}
	change()
	f.version++
	if f.terminal() {
		f.ended = time.Now()
		f.acceptsCode = false
	}
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *signInFlow) terminal() bool {
	switch f.state {
	case v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_DONE, v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_FAILED, v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_CANCELLED:
		return true
	}
	return false
}

func (f *signInFlow) fail(message string) {
	f.update(func() { f.state, f.message = v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_FAILED, message })
}

// signInPlan is how one sign-in runs: the command, where its login lands,
// and how wi checks and keeps it.
type signInPlan struct {
	spec accountsignin.Spec
	// device says the command shows a code to enter on its page, rather
	// than asking for one back.
	device bool
	// token says the command prints a Claude setup-token, which wi keeps.
	token bool
	// finish checks the login and returns the credential to set.
	finish func(ctx context.Context) (*v1.SetAccountCredentialRequest, error)
	// cleanup removes what the sign-in made that wi does not keep.
	cleanup func()
}

// signInExecutable is the driver's executable: a profile of the driver's
// own, else its command on the daemon's PATH.
func (s *Server) signInExecutable(ctx context.Context, driver string) (string, error) {
	name := driver
	if profiles, err := s.Local.AgentProfiles(ctx); err == nil {
		for _, p := range profiles.Profiles {
			if p.Driver != driver {
				continue
			}
			if value, ok := p.Config["executable"].(string); ok && value != "" {
				name = value
				break
			}
		}
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return "", precondition(fmt.Sprintf("%s is not installed on the daemon's host: %v", driver, err))
	}
	return path, nil
}

// signInEnv is the daemon's environment for a sign-in, without any login
// a variable would give the agent instead, and with no browser to open on
// the daemon's host: the person opens the link where they are.
func signInEnv(extra map[string]string) []string {
	drop := map[string]bool{}
	for _, driver := range []string{"claude", "codex", "pi", "antigravity"} {
		for _, support := range agentdriver.Accounts(driver) {
			for _, v := range []string{support.TokenVariable, support.ConfigDirVariable} {
				if v != "" {
					drop[v] = true
				}
			}
		}
	}
	env := []string{}
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		if drop[key] || strings.HasPrefix(key, "WI_") || key == "BROWSER" || key == "TERM" {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "BROWSER=true", "TERM=xterm-256color", "NO_COLOR=1")
	for k, v := range extra {
		env = append(env, k+"="+v)
	}
	return env
}

// planSignIn decides how a sign-in runs, from the driver, the provider and
// whether the placement encloses its agents.
func (s *Server) planSignIn(ctx context.Context, f *signInFlow, enclosed bool) (*signInPlan, error) {
	executable, err := s.signInExecutable(ctx, f.driver)
	if err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp("", "wi-sign-in-")
	if err != nil {
		return nil, err
	}
	plan := &signInPlan{cleanup: func() { _ = os.RemoveAll(work) }}
	request := func() *v1.SetAccountCredentialRequest {
		return &v1.SetAccountCredentialRequest{Account: f.account, Placement: f.placement, Driver: f.driver}
	}
	hostOnly := func() error {
		if enclosed {
			return invalid(fmt.Sprintf("placement %s encloses its agents: a %s login on the daemon's host is for placements without isolation", f.placement, f.driver))
		}
		return nil
	}
	switch {
	case f.driver == "claude" && f.method == v1.AccountSignInMethod_ACCOUNT_SIGN_IN_METHOD_TOKEN:
		// setup-token signs in through a configuration directory of its
		// own, which wi discards: the token is the credential.
		plan.spec = accountsignin.Spec{Command: []string{executable, "setup-token"}, Env: signInEnv(map[string]string{"CLAUDE_CONFIG_DIR": filepath.Join(work, "claude")}), Dir: work}
		plan.token = true
	case f.driver == "claude":
		if err := hostOnly(); err != nil {
			plan.cleanup()
			return nil, err
		}
		dir := s.App.AccountConfigDir(f.provider, f.name, f.driver)
		if dir == "" || os.MkdirAll(dir, 0o700) != nil {
			plan.cleanup()
			return nil, connect.NewError(connect.CodeUnavailable, errors.New("the daemon has no state directory for the account"))
		}
		env := signInEnv(map[string]string{"CLAUDE_CONFIG_DIR": dir})
		plan.spec = accountsignin.Spec{Command: []string{executable, "auth", "login", "--claudeai"}, Env: env, Dir: work}
		plan.finish = func(ctx context.Context) (*v1.SetAccountCredentialRequest, error) {
			out, err := accountsignin.Run(ctx, accountsignin.Spec{Command: []string{executable, "auth", "status", "--json"}, Env: env, Dir: work}, 30*time.Second)
			var status struct {
				LoggedIn bool `json:"loggedIn"`
			}
			if err != nil || json.Unmarshal(out, &status) != nil || !status.LoggedIn {
				return nil, errors.New("Claude does not report a login after signing in")
			}
			r := request()
			r.Credential = &v1.SetAccountCredentialRequest_ConfigDir{ConfigDir: dir}
			return r, nil
		}
	case f.driver == "codex":
		if err := hostOnly(); err != nil {
			plan.cleanup()
			return nil, err
		}
		dir := s.App.AccountConfigDir(f.provider, f.name, f.driver)
		if dir == "" || os.MkdirAll(dir, 0o700) != nil {
			plan.cleanup()
			return nil, connect.NewError(connect.CodeUnavailable, errors.New("the daemon has no state directory for the account"))
		}
		env := signInEnv(map[string]string{"CODEX_HOME": dir})
		plan.spec = accountsignin.Spec{Command: []string{executable, "login", "--device-auth"}, Env: env, Dir: work}
		plan.device = true
		plan.finish = func(ctx context.Context) (*v1.SetAccountCredentialRequest, error) {
			if _, err := accountsignin.Run(ctx, accountsignin.Spec{Command: []string{executable, "login", "status"}, Env: env, Dir: work}, 30*time.Second); err != nil {
				return nil, errors.New("Codex does not report a login after signing in")
			}
			r := request()
			r.Credential = &v1.SetAccountCredentialRequest_ConfigDir{ConfigDir: dir}
			return r, nil
		}
	default:
		support, ok := agentdriver.AccountSupportFor(f.driver, f.provider)
		if !ok || len(support.LoginCommand) == 0 || support.ConfigDirVariable == "" {
			plan.cleanup()
			return nil, invalid(fmt.Sprintf("wi cannot run a sign-in for %s on %s accounts", f.driver, f.provider))
		}
		// The driver's login file, written in a directory wi removes, and
		// kept as the account's login on the placement.
		agentDir := filepath.Join(work, "agent")
		if err := os.MkdirAll(agentDir, 0o700); err != nil {
			plan.cleanup()
			return nil, err
		}
		command := append([]string{executable}, support.LoginCommand[1:]...)
		plan.spec = accountsignin.Spec{Command: command, Env: signInEnv(map[string]string{support.ConfigDirVariable: agentDir}), Dir: work}
		plan.device = true
		plan.finish = func(context.Context) (*v1.SetAccountCredentialRequest, error) {
			content, err := os.ReadFile(filepath.Join(agentDir, support.LoginFile))
			if err != nil {
				return nil, fmt.Errorf("%s wrote no login file", f.driver)
			}
			if err := accountlogin.Check(support, content); err != nil {
				return nil, err
			}
			r := request()
			r.Credential = &v1.SetAccountCredentialRequest_Login{Login: &v1.LoginCredential{Content: content}}
			return r, nil
		}
	}
	return plan, nil
}

func (s *Server) StartAccountSignIn(ctx context.Context, req *connect.Request[v1.StartAccountSignInRequest]) (*connect.Response[v1.StartAccountSignInResponse], error) {
	if err := s.requireAccountAdmin(ctx); err != nil {
		return nil, err
	}
	if s.App == nil {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("the daemon runs no sign-ins"))
	}
	provider, name, err := parseAccount(req.Msg.Account)
	if err != nil {
		return nil, err
	}
	accounts, err := s.Local.Accounts(ctx)
	if err != nil {
		return nil, rpcError(err)
	}
	if _, ok := accounts.Find(req.Msg.Account); !ok {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no account %s", req.Msg.Account))
	}
	placements, err := s.Local.PlacementProfiles(ctx)
	if err != nil {
		return nil, rpcError(err)
	}
	placement, ok := placements.Find(req.Msg.Placement)
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no placement profile %s", req.Msg.Placement))
	}
	enclosed := placement.Isolation != "" && placement.Isolation != "none"
	driver := req.Msg.Driver
	if driver == "" {
		names := agentdriver.ProviderDriverNames(provider)
		if len(names) != 1 {
			return nil, invalid(fmt.Sprintf("%s accounts are for %s, each signing in on its own: name which", provider, strings.Join(names, " and ")))
		}
		driver = names[0]
	}
	support, ok := agentdriver.AccountSupportFor(driver, provider)
	if !ok {
		return nil, invalid(fmt.Sprintf("%s accounts are for %s, not %s", provider, strings.Join(agentdriver.ProviderDriverNames(provider), " and "), driver))
	}
	method := req.Msg.Method
	if method == v1.AccountSignInMethod_ACCOUNT_SIGN_IN_METHOD_UNSPECIFIED {
		method = v1.AccountSignInMethod_ACCOUNT_SIGN_IN_METHOD_LOGIN
		if driver == "claude" && enclosed {
			method = v1.AccountSignInMethod_ACCOUNT_SIGN_IN_METHOD_TOKEN
		}
	}
	if method == v1.AccountSignInMethod_ACCOUNT_SIGN_IN_METHOD_TOKEN && driver != "claude" {
		return nil, invalid(fmt.Sprintf("%s has no token sign-in: give an API key, or sign in", driver))
	}
	if driver == "antigravity" || (method == v1.AccountSignInMethod_ACCOUNT_SIGN_IN_METHOD_LOGIN && driver != "claude" && driver != "codex" && !support.Accepts(model.CredentialLogin)) {
		return nil, invalid(fmt.Sprintf("wi cannot run a sign-in for %s on %s accounts", driver, provider))
	}
	id, err := model.NewID()
	if err != nil {
		return nil, err
	}
	f := &signInFlow{id: id, owner: caller(ctx).principal.String(), account: req.Msg.Account, provider: provider, name: name, placement: placement.Name, driver: driver, method: method, expires: time.Now().Add(signInLifetime), state: v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_STARTING, changed: make(chan struct{}), answers: make(chan string, 1)}
	plan, err := s.planSignIn(ctx, f, enclosed)
	if err != nil {
		return nil, err
	}
	if err := s.addSignIn(f); err != nil {
		plan.cleanup()
		return nil, err
	}
	// The sign-in outlives the request, as its starter: it keeps the
	// login through SetAccountCredential with the starter's identity.
	runCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), f.expires)
	f.cancel = cancel
	go s.runSignIn(runCtx, f, plan)
	return connect.NewResponse(&v1.StartAccountSignInResponse{SignIn: f.view()}), nil
}

// addSignIn keeps a sign-in, forgetting ended ones past their time, and
// refuses one past the bound.
func (s *Server) addSignIn(f *signInFlow) error {
	s.signIns.mu.Lock()
	defer s.signIns.mu.Unlock()
	if s.signIns.flows == nil {
		s.signIns.flows = map[string]*signInFlow{}
	}
	for id, other := range s.signIns.flows {
		other.mu.Lock()
		gone := other.terminal() && time.Since(other.ended) > signInKept
		other.mu.Unlock()
		if gone {
			delete(s.signIns.flows, id)
		}
	}
	if len(s.signIns.flows) >= maxSignIns {
		return connect.NewError(connect.CodeResourceExhausted, fmt.Errorf("at most %d sign-ins at once", maxSignIns))
	}
	s.signIns.flows[f.id] = f
	return nil
}

// runSignIn runs the sign-in command, shows what it asks, passes answers,
// and keeps the login once it ends well.
func (s *Server) runSignIn(ctx context.Context, f *signInFlow, plan *signInPlan) {
	defer f.cancel()
	defer plan.cleanup()
	session, err := accountsignin.Start(plan.spec)
	if err != nil {
		f.fail(fmt.Sprintf("start %s's sign-in: %v", f.driver, err))
		return
	}
	defer session.Stop()
	token := ""
	for token == "" {
		select {
		case <-ctx.Done():
			f.mu.Lock()
			cancelled := f.state == v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_CANCELLED
			f.mu.Unlock()
			if !cancelled {
				f.fail("the sign-in was not finished in time; start it again")
			}
			return
		case code := <-f.answers:
			if err := session.Answer(code); err != nil {
				f.fail("the sign-in stopped reading its code")
				return
			}
			f.update(func() {
				f.state, f.acceptsCode, f.message = v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_VERIFYING, false, ""
			})
			continue
		case <-session.Seen():
		case <-session.Done():
		}
		screen := accountsignin.Parse(session.Output())
		if plan.token && screen.Token != "" {
			token = screen.Token
			break
		}
		select {
		case <-session.Done():
			if plan.token {
				f.fail(fmt.Sprintf("%s's sign-in ended without a token: %s", f.driver, exitText(session.Err())))
				return
			}
			s.finishSignIn(ctx, f, plan, session.Err())
			return
		default:
		}
		f.update(func() {
			if screen.URL != "" && f.url == "" {
				f.url = screen.URL
			}
			if plan.device && screen.UserCode != "" {
				f.userCode = screen.UserCode
			}
			if f.state == v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_STARTING && f.url != "" {
				f.state = v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_WAITING
			}
			if !plan.device && f.state == v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_WAITING {
				f.acceptsCode = screen.AcceptsCode || f.acceptsCode
			}
		})
	}
	f.update(func() { f.state = v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_VERIFYING })
	request := &v1.SetAccountCredentialRequest{Account: f.account, Placement: f.placement, Driver: f.driver, Credential: &v1.SetAccountCredentialRequest_Token{Token: []byte(token)}}
	s.keepSignIn(ctx, f, request)
}

// finishSignIn checks a login command that ended, and keeps its login.
func (s *Server) finishSignIn(ctx context.Context, f *signInFlow, plan *signInPlan, exit error) {
	f.update(func() { f.state, f.acceptsCode = v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_VERIFYING, false })
	if exit != nil {
		f.fail(fmt.Sprintf("%s's sign-in failed: %s", f.driver, exitText(exit)))
		return
	}
	request, err := plan.finish(ctx)
	if err != nil {
		f.fail(err.Error())
		return
	}
	s.keepSignIn(ctx, f, request)
}

// keepSignIn sets the login as the account's credential, as the starter.
func (s *Server) keepSignIn(ctx context.Context, f *signInFlow, request *v1.SetAccountCredentialRequest) {
	out, err := s.SetAccountCredential(ctx, connect.NewRequest(request))
	if token, ok := request.Credential.(*v1.SetAccountCredentialRequest_Token); ok {
		clear(token.Token)
	}
	if login := request.GetLogin(); login != nil {
		clear(login.Content)
	}
	if err != nil {
		f.fail(fmt.Sprintf("keep the login: %v", err))
		return
	}
	f.update(func() {
		f.state, f.after, f.message = v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_DONE, out.Msg.Account, ""
		f.url, f.userCode = "", ""
	})
}

func exitText(err error) string {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Sprintf("exit status %d", exit.ExitCode())
	}
	if err == nil {
		return "it ended"
	}
	return err.Error()
}

// ownSignIn is the caller's sign-in by ID.
func (s *Server) ownSignIn(ctx context.Context, id string) (*signInFlow, error) {
	if err := s.requireAccountAdmin(ctx); err != nil {
		return nil, err
	}
	s.signIns.mu.Lock()
	f, ok := s.signIns.flows[id]
	s.signIns.mu.Unlock()
	if !ok || f.owner != caller(ctx).principal.String() {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no sign-in %s", id))
	}
	return f, nil
}

func (s *Server) GetAccountSignIn(ctx context.Context, req *connect.Request[v1.GetAccountSignInRequest]) (*connect.Response[v1.GetAccountSignInResponse], error) {
	f, err := s.ownSignIn(ctx, req.Msg.Id)
	if err != nil {
		return nil, err
	}
	timer := time.NewTimer(signInWait)
	defer timer.Stop()
	for {
		f.mu.Lock()
		newer, changed := f.version > req.Msg.AfterVersion, f.changed
		f.mu.Unlock()
		if newer {
			break
		}
		select {
		case <-changed:
			continue
		case <-timer.C:
		case <-ctx.Done():
		}
		break
	}
	return connect.NewResponse(&v1.GetAccountSignInResponse{SignIn: f.view()}), nil
}

func (s *Server) AnswerAccountSignIn(ctx context.Context, req *connect.Request[v1.AnswerAccountSignInRequest]) (*connect.Response[v1.AnswerAccountSignInResponse], error) {
	f, err := s.ownSignIn(ctx, req.Msg.Id)
	if err != nil {
		return nil, err
	}
	code := strings.TrimSpace(req.Msg.Code)
	if code == "" || len(code) > maxSignInCode || strings.ContainsAny(code, " \t\r\n\x00") {
		return nil, invalid("the code is one word of at most 4 KiB")
	}
	f.mu.Lock()
	accepts := f.acceptsCode && f.state == v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_WAITING
	f.mu.Unlock()
	if !accepts {
		return nil, precondition("the sign-in is not waiting for a code")
	}
	select {
	case f.answers <- code:
	default:
		return nil, precondition("the sign-in already has a code")
	}
	f.mu.Lock()
	f.acceptsCode = false
	f.mu.Unlock()
	return connect.NewResponse(&v1.AnswerAccountSignInResponse{SignIn: f.view()}), nil
}

func (s *Server) CancelAccountSignIn(ctx context.Context, req *connect.Request[v1.CancelAccountSignInRequest]) (*connect.Response[v1.CancelAccountSignInResponse], error) {
	f, err := s.ownSignIn(ctx, req.Msg.Id)
	if err != nil {
		return nil, err
	}
	f.update(func() { f.state, f.message = v1.AccountSignInState_ACCOUNT_SIGN_IN_STATE_CANCELLED, "" })
	if f.cancel != nil {
		f.cancel()
	}
	return connect.NewResponse(&v1.CancelAccountSignInResponse{SignIn: f.view()}), nil
}

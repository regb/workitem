package coordinator

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/regb/workitem/internal/xdg"
	"io"
	"net"
	"net/http"

	"github.com/regb/workitem/internal/apitransport"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/regb/workitem/internal/diskspace"
	gitpkg "github.com/regb/workitem/internal/git"
	"github.com/regb/workitem/internal/model"
	"github.com/regb/workitem/internal/options"
	"github.com/regb/workitem/internal/store"
	"github.com/regb/workitem/internal/version"
)

type Server struct {
	dataRoot                   string
	socketPath                 string
	database                   *Database
	observer                   *ExternalObserver
	native                     *store.Store
	listener                   *net.UnixListener
	hostListener               *net.UnixListener
	apiHandler                 http.Handler
	apiServers                 []*apitransport.Server
	serversMu                  sync.Mutex
	beforeClose                func()
	runtimeSettingsObserver    func(string, string, map[string]string, bool)
	runtimeSettlementObserver  func(string)
	runtimeEventObserver       func(RuntimeSemanticEvent)
	startedAt                  time.Time
	buildIdentity              string
	domainMu                   domainLock
	notifyMu                   sync.Mutex
	eventNotify                chan struct{}
	importMu                   sync.RWMutex
	lastConversationImport     ConversationImportReport
	conversationDecoders       ConversationDecoders
	repositorySettingsRegistry *options.Registry
	managed                    bool
	receiptRetention           time.Duration
	leases                     *leaseTable
	closed                     chan struct{}
	closeDone                  chan struct{}
	closeOnce                  sync.Once
	wg                         sync.WaitGroup
}

// SetManaged marks a daemon a service manager owns, before Serve. Its status
// reports it.
func (s *Server) SetManaged(managed bool) { s.managed = managed }

// ConfigureRepositorySettings installs trusted declarative schemas before Serve.
// Clients cannot register schemas or authorize their own setting writes.
func (s *Server) ConfigureRepositorySettings(registry *options.Registry) {
	s.repositorySettingsRegistry = registry
}

func NewServer(dataRoot, socketPath string, decoders ...ConversationDecoders) (*Server, error) {
	runtimeRoot, stateRoot := environmentRoots(dataRoot)
	return newServer(dataRoot, runtimeRoot, stateRoot, socketPath, firstConversationDecoders(decoders))
}

// ServerConfig places a server whose directories are given rather than
// found in the process environment.
type ServerConfig struct {
	// Paths name the data root and its runtime and state directories, where
	// the server observes runtimes and setups.
	Paths xdg.Paths
	// Socket is the public API socket.
	Socket   string
	Decoders ConversationDecoders
	// ReceiptRetention is how long command receipts are kept; zero keeps
	// them forever.
	ReceiptRetention time.Duration
}

// NewServerAt serves config.Paths.DataRoot like NewServer.
func NewServerAt(config ServerConfig) (*Server, error) {
	server, err := newServer(config.Paths.DataRoot, config.Paths.DataRuntimeRoot, config.Paths.DataStateRoot, config.Socket, config.Decoders)
	if err == nil {
		server.receiptRetention = config.ReceiptRetention
	}
	return server, err
}

func newServer(dataRoot, runtimeRoot, stateRoot, socketPath string, conversationDecoders ConversationDecoders) (*Server, error) {
	if strings.TrimSpace(socketPath) == "" {
		return nil, errors.New("socket path is required")
	}
	// A database left as it is serves as well, only larger.
	compact := compaction{path: DatabasePath(dataRoot), minimum: compactMinimum, free: diskspace.Statfs, announce: func(message string) func() {
		fmt.Fprintf(os.Stderr, "wi: %s\n", message)
		return announceStartup(stateRoot, message)
	}}
	if err := compact.run(); err != nil {
		fmt.Fprintf(os.Stderr, "wi: the database was not compacted: %v\n", err)
	}
	database, err := OpenDatabase(dataRoot)
	if err != nil {
		return nil, err
	}
	nativeStore := store.New(dataRoot)
	if err := MaterializeNativeWrites(context.Background(), database, nativeStore); err != nil {
		database.Close()
		return nil, fmt.Errorf("materialize native writes: %w", err)
	}
	if _, err := database.RecoverClosedSlugs(time.Now()); err != nil {
		database.Close()
		return nil, fmt.Errorf("recover closed slugs: %w", err)
	}
	if err := CleanupOrphanedStages(database); err != nil {
		database.Close()
		return nil, fmt.Errorf("clean orphaned command staging: %w", err)
	}
	conversationReport, err := ImportConversations(context.Background(), database, dataRoot, conversationDecoders)
	if err != nil {
		database.Close()
		return nil, fmt.Errorf("index native conversations: %w", err)
	}
	observer := newExternalObserver(database, runtimeRoot, stateRoot)
	if err := observer.Reconcile(context.Background()); err != nil {
		database.Close()
		return nil, fmt.Errorf("build external observations: %w", err)
	}
	if err := prepareSocketPath(socketPath); err != nil {
		database.Close()
		return nil, err
	}
	listener, err := listenUnixSocket(socketPath)
	if err != nil {
		database.Close()
		return nil, fmt.Errorf("listen on coordinator socket: %w", err)
	}
	server := &Server{domainMu: domainLock{slow: database.slow}, dataRoot: dataRoot, socketPath: socketPath, database: database, observer: observer, native: nativeStore, listener: listener, startedAt: time.Now().UTC(), buildIdentity: version.BuildIdentity(), lastConversationImport: conversationReport, conversationDecoders: conversationDecoders, leases: newLeaseTable(), eventNotify: make(chan struct{}), closed: make(chan struct{}), closeDone: make(chan struct{})}
	return server, nil
}

func listenUnixSocket(path string) (*net.UnixListener, error) {
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		listener.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("secure coordinator socket: %w", err)
	}
	return listener, nil
}

func prepareSocketPath(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create coordinator runtime directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("secure coordinator runtime directory: %w", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("refusing to replace non-socket coordinator path %s", path)
	}
	conn, dialErr := net.DialTimeout("unix", path, 100*time.Millisecond)
	if dialErr == nil {
		conn.Close()
		return fmt.Errorf("coordinator is already listening on %s", path)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove stale coordinator socket: %w", err)
	}
	return nil
}

func (s *Server) Serve(ctx context.Context) error {
	s.wg.Add(1)
	go s.reconcilePi(ctx)
	s.wg.Add(1)
	go s.reconcileExternal(ctx)
	s.wg.Add(1)
	go s.sweepBlockers(ctx)
	s.wg.Add(1)
	go s.maintainDatabase(ctx)
	go func() {
		select {
		case <-ctx.Done():
			s.Close()
		case <-s.closed:
		}
	}()
	failures := make(chan error, 2)
	if s.apiHandler == nil {
		go s.acceptConnections(s.listener, AccessOperator, failures)
	} else {
		serve := func(listener *net.UnixListener) {
			if listener == nil {
				return
			}
			s.serversMu.Lock()
			select {
			case <-s.closed:
				s.serversMu.Unlock()
				return
			default:
			}
			server, _ := apitransport.NewServer(s.apiHandler)
			s.apiServers = append(s.apiServers, server)
			s.serversMu.Unlock()
			go func() {
				if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
					select {
					case <-s.closed:
					default:
						failures <- err
					}
				}
			}()
		}
		serve(s.listener)
		if s.hostListener != nil {
			go s.acceptConnections(s.hostListener, AccessRuntimeHost, failures)
		}
	}
	select {
	case <-s.closed:
		<-s.closeDone
		return nil
	case err := <-failures:
		return err
	}
}

func (s *Server) acceptConnections(listener *net.UnixListener, access string, failures chan<- error) {
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			select {
			case <-s.closed:
				return
			default:
				failures <- fmt.Errorf("accept %s coordinator connection: %w", access, err)
				return
			}
		}
		if err := validatePeerOwnership(conn); err != nil {
			_ = conn.Close()
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.handle(conn, access)
		}()
	}
}

// ConversationFullImportInterval bounds how late the background import
// indexes records written to the conversation of an item that is not active,
// such as an agent's last output after its item was shelved or closed. Only
// active items run agents, so the import covers them on every tick.
const ConversationFullImportInterval = 30 * time.Second

// usageFilesInterval is how often the import looks for the usage of
// subagents, in files of their own: it lists directories, unlike the import
// of conversations.
const usageFilesInterval = 5 * time.Second

func (s *Server) reconcilePi(ctx context.Context) {
	defer s.wg.Done()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	lastFull, lastUsageFiles := time.Now(), time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.closed:
			return
		case now := <-ticker.C:
			full := now.Sub(lastFull) >= ConversationFullImportInterval
			usageFiles := full || now.Sub(lastUsageFiles) >= usageFilesInterval
			if usageFiles {
				lastUsageFiles = now
			}
			conversationReport, conversationErr := importConversations(ctx, s.database, s.dataRoot, importOptions{activeOnly: !full, usageFiles: usageFiles}, s.conversationDecoders, s.domainMu.as("conversation import"))
			if full && conversationErr == nil {
				lastFull = now
			}
			if conversationErr == nil {
				s.importMu.Lock()
				s.lastConversationImport = conversationReport
				s.importMu.Unlock()
			}
		}
	}
}

// BlockerSweepInterval bounds how long a met time or item condition can leave
// an item blocked. The open-blocker check itself treats expired time blockers
// as cleared immediately; the sweep makes the clearance durable history.
const BlockerSweepInterval = 5 * time.Second

func (s *Server) sweepBlockers(ctx context.Context) {
	defer s.wg.Done()
	ticker := time.NewTicker(BlockerSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.closed:
			return
		case <-ticker.C:
			s.domainMu.LockFor("blocker sweep")
			if _, err := s.database.SweepBlockers(time.Now()); err != nil {
				fmt.Fprintf(os.Stderr, "wi: blocker sweep: %v\n", err)
			}
			if err := s.database.MaintainTokenUsage(time.Now(), time.Local); err != nil {
				fmt.Fprintf(os.Stderr, "wi: collapse old token usage: %v\n", err)
			}
			s.domainMu.Unlock()
		}
	}
}

func (s *Server) reconcileExternal(ctx context.Context) {
	defer s.wg.Done()
	runtimeTicker := time.NewTicker(2 * time.Second)
	// Inspection runs outside the domain lock, so it can keep observations
	// fresh for readers that do not inspect themselves (wi next, the web
	// dashboard). It is the only periodic one: Git status of every active
	// checkout is most of what an idle daemon costs, and what it finds
	// changed reaches watchers through the change log.
	worktreeTicker := time.NewTicker(10 * time.Second)
	defer runtimeTicker.Stop()
	defer worktreeTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.closed:
			return
		case <-runtimeTicker.C:
			s.reconcile(ctx, false)
		case <-worktreeTicker.C:
			s.reconcile(ctx, true)
		}
	}
}

// reconcile inspects outside the domain lock, then folds the inspection
// into observations under it.
func (s *Server) reconcile(ctx context.Context, worktrees bool) {
	inspection, err := s.observer.Inspect(ctx, worktrees)
	if err != nil {
		return
	}
	s.domainMu.LockFor("observation")
	defer s.domainMu.Unlock()
	_ = s.observer.ReconcileWith(ctx, inspection)
}

func (s *Server) activityBarrier(ctx context.Context) (ActivityBarrierResult, error) {
	inspection, report, err := s.prepareBarrier(ctx)
	if err != nil {
		return ActivityBarrierResult{}, err
	}
	s.domainMu.LockFor("activity barrier")
	defer s.domainMu.Unlock()
	return s.refreshActionabilityLocked(ctx, inspection, report)
}

// prepareBarrier does the slow part of a barrier without the domain lock, so
// runtime events keep flowing meanwhile: it inspects Git, tmux and processes
// while importing new conversation records, which holds the lock only to
// apply them.
func (s *Server) prepareBarrier(ctx context.Context) (*Inspection, ConversationImportReport, error) {
	var report ConversationImportReport
	var importErr error
	imported := make(chan struct{})
	go func() {
		defer close(imported)
		report, importErr = importConversations(ctx, s.database, s.dataRoot, importOptions{activeOnly: true}, s.conversationDecoders, s.domainMu.as("conversation import"))
	}()
	inspection, err := s.observer.Inspect(ctx, true)
	<-imported
	if err == nil {
		err = importErr
	}
	return inspection, report, err
}

// refreshActionabilityLocked folds a barrier's inspection into observations
// under the domain lock.
func (s *Server) refreshActionabilityLocked(ctx context.Context, inspection *Inspection, report ConversationImportReport) (ActivityBarrierResult, error) {
	if err := s.observer.ReconcileWith(ctx, inspection); err != nil {
		return ActivityBarrierResult{}, err
	}
	s.importMu.Lock()
	s.lastConversationImport = report
	s.importMu.Unlock()
	status, err := s.database.Status()
	if err != nil {
		return ActivityBarrierResult{}, err
	}
	observedAt := time.Now().UTC()
	return ActivityBarrierResult{Projection: ProjectionMetadata{Revision: status.GlobalSequence, Source: "daemon.activity_barrier", ObservedAt: observedAt, Fresh: true, Warnings: append([]string(nil), report.Warnings...)}, ConversationImport: report}, nil
}

// actionabilitySnapshot ranks what needs attention for wi next. Navigation
// must be instant, so it inspects nothing outside Wi: live runtimes report
// their own activity, and processes, terminals and worktrees come from the
// background inspection (at most 2 s old for processes, 10 s for Git). It
// imports new conversation records, so a reply just written counts.
func (s *Server) actionabilitySnapshot(ctx context.Context, currentItemID string, options ActionabilityQueueOptions) (ActionabilitySnapshotResult, error) {
	report, err := importConversations(ctx, s.database, s.dataRoot, importOptions{activeOnly: true}, s.conversationDecoders, s.domainMu.as("conversation import"))
	if err != nil {
		return ActionabilitySnapshotResult{}, err
	}
	s.domainMu.LockFor("actionability snapshot")
	defer s.domainMu.Unlock()
	if err := s.observer.ReconcileActionability(ctx); err != nil {
		return ActionabilitySnapshotResult{}, err
	}
	s.importMu.Lock()
	s.lastConversationImport = report
	s.importMu.Unlock()
	status, err := s.database.Status()
	if err != nil {
		return ActionabilitySnapshotResult{}, err
	}
	queue, err := s.database.ActionabilityQueue(options)
	if err != nil {
		return ActionabilitySnapshotResult{}, err
	}
	projection := ProjectionMetadata{Revision: status.GlobalSequence, Source: "daemon.actionability_snapshot", ObservedAt: time.Now().UTC(), Fresh: true, Warnings: append([]string(nil), report.Warnings...)}
	// The report is kept for other readers.
	report.Warnings = append([]string(nil), report.Warnings...)
	return ActionabilitySnapshotResult{Projection: projection, ConversationImport: report, Queue: queue, Selection: SelectActionability(queue, currentItemID)}, nil
}

// projectedActionabilitySnapshot never imports native content, reconciles
// observations, takes domainMu, or starts a write transaction. A list must not
// queue behind refresh work, whose mutex and bbolt waits ignore deadlines.
func (s *Server) projectedActionabilitySnapshot(ctx context.Context, currentItemID string, options ActionabilityQueueOptions) (ActionabilitySnapshotResult, error) {
	if err := ctx.Err(); err != nil {
		return ActionabilitySnapshotResult{}, err
	}
	queue, err := s.database.ActionabilityQueue(options)
	if err != nil {
		return ActionabilitySnapshotResult{}, err
	}
	status, err := s.database.Status()
	if err != nil {
		return ActionabilitySnapshotResult{}, err
	}
	return ActionabilitySnapshotResult{Projection: ProjectionMetadata{Revision: status.GlobalSequence, Source: "daemon.actionability_projection", ObservedAt: time.Now().UTC()}, Queue: queue, Selection: SelectActionability(queue, currentItemID)}, nil
}

func (s *Server) publishRuntimeEvent() {
	s.notifyMu.Lock()
	close(s.eventNotify)
	s.eventNotify = make(chan struct{})
	s.notifyMu.Unlock()
}

func (s *Server) runtimeEventWaiter() <-chan struct{} {
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	return s.eventNotify
}

func (s *Server) Close() error {
	var result error
	s.closeOnce.Do(func() {
		close(s.closed)
		s.serversMu.Lock()
		servers := append([]*apitransport.Server(nil), s.apiServers...)
		s.serversMu.Unlock()
		for _, server := range servers {
			_ = server.Close()
		}
		if s.hostListener != nil {
			_ = s.hostListener.Close()
			_ = os.Remove(InternalSocketPath(s.socketPath))
		}
		if s.beforeClose != nil {
			s.beforeClose()
		}
		if s.listener != nil {
			result = s.listener.Close()
		}
		s.wg.Wait()
		s.database.slow.flush()
		if err := s.database.Close(); result == nil {
			result = err
		}
		_ = os.Remove(s.socketPath)
		close(s.closeDone)
	})
	return result
}

func (s *Server) handle(conn *net.UnixConn, access string) {
	defer conn.Close()
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 4096), MaxRequestBytes)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			s.writeError(conn, "", "request_too_large", fmt.Sprintf("request exceeds %d bytes", MaxRequestBytes))
		} else {
			s.writeError(conn, "", "invalid_request", "empty request")
		}
		return
	}
	var request Request
	if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
		s.writeError(conn, request.ID, "invalid_request", "decode request: "+err.Error())
		return
	}
	s.dispatchWire(context.Background(), conn, request, access)
}

func (s *Server) dispatchWire(ctx context.Context, conn io.Writer, request Request, access string) {
	result, err := s.dispatch(ctx, request, access)
	if err != nil {
		var protocolError *ProtocolError
		if !errors.As(err, &protocolError) {
			protocolError = protocolErr("internal_error", err)
		}
		s.writeError(conn, request.ID, protocolError.Code, protocolError.Message)
		return
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		s.writeError(conn, request.ID, "internal_error", err.Error())
		return
	}
	_ = json.NewEncoder(conn).Encode(Response{ProtocolVersion: ProtocolVersion, BuildIdentity: s.buildIdentity, ID: request.ID, OK: true, Result: encoded})
}

func (s *Server) dispatch(ctx context.Context, request Request, access string) (any, error) {
	if request.ProtocolVersion != ProtocolVersion {
		return nil, &ProtocolError{Code: "protocol_mismatch", Message: fmt.Sprintf("unsupported protocol %d; expected %d", request.ProtocolVersion, ProtocolVersion)}

	}
	// A build mismatch alone is not permission to replace this writer. Old
	// clients must not shut down a daemon whose database they cannot open.
	// Health reads and fenced runtime facts do not interpret durable schema;
	// keeping these independent also preserves existing runtime event hosts.
	if request.Method != MethodPing && request.Method != MethodStatus && request.Method != MethodRuntimeEvent && request.SchemaVersion != SchemaVersion {
		return nil, &ProtocolError{Code: "schema_mismatch", Message: fmt.Sprintf("client database schema %d cannot control daemon schema %d; use a matching wi build", request.SchemaVersion, SchemaVersion)}

	}
	if request.BuildIdentity != "" && request.BuildIdentity != s.buildIdentity && request.Method != MethodStatus && request.Method != MethodRuntimeEvent {
		return nil, &ProtocolError{Code: "build_mismatch", Message: "client and daemon builds differ; restart the older process"}

	}
	if strings.TrimSpace(request.ID) == "" || strings.TrimSpace(request.Method) == "" {
		return nil, &ProtocolError{Code: "invalid_request", Message: "request id and method are required"}

	}
	if access == AccessRuntimeHost && !hostMethodAllowed(request.Method) {
		return nil, &ProtocolError{Code: "permission_denied", Message: "private runtime host endpoint does not allow " + request.Method}
	}
	var result any
	switch request.Method {
	case MethodPing:
		result = map[string]any{"pong": true}
	case MethodStatus:
		status, err := s.status()
		if err != nil {
			return nil, protocolErr("database_error", err)

		}
		status.Access = access
		result = status
	case MethodConversation:
		var itemRequest ItemRequest
		if err := json.Unmarshal(request.Payload, &itemRequest); err != nil || !model.ValidID(itemRequest.ItemID) {
			return nil, &ProtocolError{Code: "invalid_request", Message: "valid item_id is required"}

		}
		var session ConversationIndex
		found, err := s.database.ReadProjection(ConversationProjection, itemRequest.ItemID, &session)
		if err != nil {
			return nil, protocolErr("database_error", err)

		}
		s.importMu.RLock()
		conversationWarnings := append([]string(nil), s.lastConversationImport.Warnings...)
		s.importMu.RUnlock()
		result = ConversationProjectionResult{Projection: ProjectionMetadata{Revision: uint64(session.Offset), Source: session.Source, ObservedAt: session.ObservedAt, Fresh: found, Warnings: conversationWarnings}, Found: found, Conversation: session}
	case MethodLeaseGet:
		var itemRequest ItemRequest
		if err := json.Unmarshal(request.Payload, &itemRequest); err != nil || !model.ValidID(itemRequest.ItemID) {
			return nil, &ProtocolError{Code: "invalid_request", Message: "valid item_id is required"}

		}
		result = model.LeaseResult{Lease: s.leases.get(itemRequest.ItemID, time.Now().UTC())}
	case MethodLeaseAcquire, MethodLeaseRelease:
		var leaseRequest model.LeaseRequest
		if err := json.Unmarshal(request.Payload, &leaseRequest); err != nil {
			return nil, &ProtocolError{Code: "invalid_request", Message: "decode lease request: " + err.Error()}

		}
		var leaseResult model.LeaseResult
		var err error
		before := s.leases.get(leaseRequest.ItemID, time.Now().UTC())
		if request.Method == MethodLeaseAcquire {
			leaseResult, err = s.leases.acquire(leaseRequest, time.Now().UTC())
		} else {
			leaseResult, err = s.leases.release(leaseRequest)
		}
		if err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		// A handover changes who may write; a renewal changes nothing readers show.
		if leaseResult.Granted && (request.Method == MethodLeaseRelease || before == nil || leaseResult.Lease == nil || before.ID != leaseResult.Lease.ID) {
			s.database.changes.record(leaseRequest.ItemID)
		}
		result = leaseResult
	case MethodItemResources:
		var itemRequest ItemRequest
		if err := json.Unmarshal(request.Payload, &itemRequest); err != nil || !model.ValidID(itemRequest.ItemID) {
			return nil, &ProtocolError{Code: "invalid_request", Message: "valid item_id is required"}

		}
		resources := ItemResourcesResult{}
		var runtime model.AgentRuntime
		if found, err := s.database.ReadProjection(RuntimeOwnershipProjection, itemRequest.ItemID, &runtime); err != nil {
			return nil, protocolErr("database_error", err)

		} else if found {
			resources.Runtime = &runtime
		}
		var terminal model.TerminalRuntime
		if found, err := s.database.ReadProjection(TerminalOwnershipProjection, itemRequest.ItemID, &terminal); err != nil {
			return nil, protocolErr("database_error", err)

		} else if found {
			resources.Terminal = &terminal
		}
		result = resources
	case MethodAgentObservation:
		var itemRequest ItemRequest
		if err := json.Unmarshal(request.Payload, &itemRequest); err != nil || !model.ValidID(itemRequest.ItemID) {
			return nil, &ProtocolError{Code: "invalid_request", Message: "valid item_id is required"}

		}
		var observation AgentObservation
		found, err := s.database.AgentObservation(itemRequest.ItemID, &observation)
		if err != nil {
			return nil, protocolErr("database_error", err)

		}
		result = AgentObservationResult{Projection: ProjectionMetadata{Revision: uint64(observation.ObservedAt.UnixNano()), Source: "daemon.external_observer", ObservedAt: observation.ObservedAt, Fresh: found && time.Since(observation.ObservedAt) < 5*time.Second, Warnings: append([]string(nil), observation.Warnings...)}, Found: found, Observation: observation}
	case MethodCanonicalManifest:
		var itemRequest ItemRequest
		if err := json.Unmarshal(request.Payload, &itemRequest); err != nil || !model.ValidID(itemRequest.ItemID) {
			return nil, &ProtocolError{Code: "invalid_request", Message: "valid item_id is required"}

		}
		canonical, err := s.database.CanonicalManifest(itemRequest.ItemID)
		if err != nil {
			return nil, protocolErr("database_error", err)

		}
		result = canonical
	case MethodActivityBarrier:
		barrierCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		barrier, err := s.activityBarrier(barrierCtx)
		cancel()
		if err != nil {
			return nil, protocolErr("barrier_error", err)

		}
		result = barrier
	case MethodActionability:
		var snapshotRequest ActionabilitySnapshotRequest
		if err := json.Unmarshal(request.Payload, &snapshotRequest); err != nil {
			return nil, &ProtocolError{Code: "invalid_request", Message: "decode actionability snapshot: " + err.Error()}

		}
		if snapshotRequest.CurrentItemID != "" && !model.ValidID(snapshotRequest.CurrentItemID) {
			return nil, &ProtocolError{Code: "invalid_request", Message: "current_item_id must be empty or valid"}

		}
		snapshotCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		var snapshot ActionabilitySnapshotResult
		var err error
		if snapshotRequest.ProjectedOnly {
			snapshot, err = s.projectedActionabilitySnapshot(snapshotCtx, snapshotRequest.CurrentItemID, snapshotRequest.Queue)
		} else {
			snapshot, err = s.actionabilitySnapshot(snapshotCtx, snapshotRequest.CurrentItemID, snapshotRequest.Queue)
		}
		cancel()
		if err != nil {
			return nil, protocolErr("snapshot_error", err)

		}
		result = snapshot
	case MethodAttentionActivity:
		var itemRequest ItemRequest
		if err := json.Unmarshal(request.Payload, &itemRequest); err != nil || !model.ValidID(itemRequest.ItemID) {
			return nil, &ProtocolError{Code: "invalid_request", Message: "valid item_id is required"}

		}
		activity, err := s.database.AttentionActivity(itemRequest.ItemID)
		if err != nil {
			return nil, protocolErr("database_error", err)

		}
		result = activity
	case MethodItemEvents:
		var itemRequest ItemRequest
		if err := json.Unmarshal(request.Payload, &itemRequest); err != nil || !model.ValidID(itemRequest.ItemID) {
			return nil, &ProtocolError{Code: "invalid_request", Message: "valid item_id is required"}

		}
		domainEvents, err := s.database.ListItemEvents(itemRequest.ItemID)
		if err != nil {
			return nil, protocolErr("database_error", err)

		}
		events := make([]model.Event, 0, len(domainEvents))
		for _, event := range domainEvents {
			events = append(events, event.toModelEvent())
		}
		result = ItemEventsResult{Events: events}
	case MethodChangesWait:
		var changesRequest ChangesRequest
		if err := json.Unmarshal(request.Payload, &changesRequest); err != nil || changesRequest.WaitMillis < 0 || changesRequest.WaitMillis > 30000 {
			return nil, &ProtocolError{Code: "invalid_request", Message: "valid after and wait_millis are required"}

		}
		changes, waiter := s.database.changes.since(changesRequest.Epoch, changesRequest.After)
		if !changes.All && len(changes.ItemIDs) == 0 && changesRequest.WaitMillis > 0 {
			timer := time.NewTimer(time.Duration(changesRequest.WaitMillis) * time.Millisecond)
			select {
			case <-waiter:
			case <-timer.C:
			case <-s.closed:
			}
			timer.Stop()
			changes, _ = s.database.changes.since(changesRequest.Epoch, changesRequest.After)
		}
		result = changes
	case MethodRuntimeEvents:
		var eventsRequest RuntimeEventsRequest
		if err := json.Unmarshal(request.Payload, &eventsRequest); err != nil || !model.ValidID(eventsRequest.ItemID) || eventsRequest.Limit < 0 || eventsRequest.Limit > 10000 || eventsRequest.WaitMillis < 0 || eventsRequest.WaitMillis > 30000 {
			return nil, &ProtocolError{Code: "invalid_request", Message: "valid item_id, limit, and wait_millis are required"}

		}
		if eventsRequest.Latest {
			sequence, err := s.database.LatestSequence()
			if err != nil {
				return nil, protocolErr("database_error", err)
			}
			result = RuntimeEventsResult{Events: []DomainEvent{}, LastSequence: sequence}
			break
		}
		// Take the waiter before reading, so an event committed after the read
		// still wakes this poll.
		waiter := s.runtimeEventWaiter()
		eventsResult, err := s.database.RuntimeEvents(eventsRequest.ItemID, eventsRequest.AfterSequence, eventsRequest.Limit)
		if err != nil {
			return nil, protocolErr("database_error", err)

		}
		if len(eventsResult.Events) == 0 && eventsRequest.WaitMillis > 0 {
			timer := time.NewTimer(time.Duration(eventsRequest.WaitMillis) * time.Millisecond)
			select {
			case <-waiter:
			case <-timer.C:
			case <-s.closed:
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			eventsResult, err = s.database.RuntimeEvents(eventsRequest.ItemID, eventsRequest.AfterSequence, eventsRequest.Limit)
			if err != nil {
				return nil, protocolErr("database_error", err)

			}
		}
		result = eventsResult
	case MethodRuntimeEvent:
		var runtimeEvent RuntimeSemanticEvent
		if err := json.Unmarshal(request.Payload, &runtimeEvent); err != nil {
			return nil, &ProtocolError{Code: "invalid_request", Message: "decode runtime event: " + err.Error()}

		}
		s.domainMu.LockFor(request.Method)
		var previous model.AgentRuntime
		if len(runtimeEvent.Settings) > 0 {
			_, _ = s.database.ReadProjection(RuntimeOwnershipProjection, runtimeEvent.WorkItemID, &previous)
		}
		runtimeResult, err := IngestRuntimeEvent(ctx, s.database, runtimeEvent)
		s.domainMu.Unlock()
		if err == nil && !runtimeResult.Duplicate && s.runtimeEventObserver != nil {
			s.runtimeEventObserver(runtimeEvent)
		}
		if err == nil && !runtimeResult.Duplicate && runtimeEvent.Type == "agent.settled" && s.runtimeSettlementObserver != nil {
			s.runtimeSettlementObserver(runtimeEvent.WorkItemID)
		}
		if err == nil && !runtimeResult.Duplicate && len(runtimeEvent.Settings) > 0 && s.runtimeSettingsObserver != nil {
			s.runtimeSettingsObserver(runtimeEvent.WorkItemID, runtimeEvent.RuntimeID, runtimeEvent.Settings, len(previous.Settings) > 0)
		}
		if err != nil {
			var ownerMismatch *RuntimeOwnerMismatchError
			var rejected *RuntimeEventRejection
			code := "database_error"
			switch {
			case errors.As(err, &ownerMismatch):
				code = "runtime_owner_mismatch"
			case errors.As(err, &rejected) || errors.Is(err, store.ErrNotFound):
				code = "runtime_event_error"
			}
			return nil, &ProtocolError{Code: code, Message: err.Error()}
		}
		if !runtimeResult.Duplicate {
			s.publishRuntimeEvent()
		}
		result = runtimeResult
	case MethodStoreCommand:
		var storeRequest StoreCommandRequest
		if err := json.Unmarshal(request.Payload, &storeRequest); err != nil {
			return nil, &ProtocolError{Code: "invalid_request", Message: "decode store command: " + err.Error()}

		}
		s.domainMu.LockFor(request.Method + " " + compactIdentifier(storeRequest.Command.Operation, 64))
		if access == AccessRuntimeHost {
			if err := s.validateHostStoreMutation(storeRequest); err != nil {
				s.domainMu.Unlock()
				return nil, protocolErr("runtime_owner_mismatch", err)
			}
		}
		err := StageStoreMutation(s.database, storeRequest.Command, storeRequest.Payload)
		var storeResult StoreCommandResult
		committed := false
		if err == nil {
			storeResult, err = s.database.ExecuteStoreCommand(storeRequest.Command, storeRequest.Payload)
			committed = err == nil
		}
		if committed {
			err = MaterializeNativeWrites(ctx, s.database, s.native)
		}
		if err == nil || !committed {
			RemoveStagedStoreMutation(s.database, storeRequest.Command.ID)
		}
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("command_error", err)

		}
		result = storeResult
	case MethodCreateItem:
		var createRequest CreateItemRequest
		if err := json.Unmarshal(request.Payload, &createRequest); err != nil {
			return nil, &ProtocolError{Code: "invalid_request", Message: "decode create command: " + err.Error()}

		}
		if err := s.validateUpstreamBranch(ctx, createRequest.Command.Manifest); err != nil {
			return nil, protocolErr("invalid_request", err)
		}
		if ref := createRequest.Command.Manifest.Repository; ref.ID != "" {
			source, err := s.database.RepositorySource(ctx, RepositorySourceRequest{Selector: ref.ID, Revision: ref.CreatedFromCommit, SkipLabels: true})
			if err != nil || source.Commit != ref.CreatedFromCommit {
				return nil, &ProtocolError{Code: "invalid_request", Message: "created-from commit is not present in the registered repository"}

			}
			git := gitpkg.New("git")
			pin := "refs/wi/pins/" + ref.CreatedFromCommit
			if _, err := git.RevParse(ctx, source.GitDir, pin); err != nil {
				if err := git.UpdateRef(ctx, source.GitDir, pin, source.Commit, "", "wi: retain item base"); err != nil {
					return nil, protocolErr("repository_error", err)

				}
			}
		}
		if err := validateCreateDescription(createRequest.Command, createRequest.Description); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		s.domainMu.LockFor(request.Method)
		err := StageDescription(s.database, createRequest.Command.ID, createRequest.Description)
		var createResult CreateItemResult
		committed := false
		if err == nil {
			createResult, err = s.database.ExecuteCreateItemCommand(createRequest.Command)
			committed = err == nil
		}
		if committed {
			err = MaterializeNativeWrites(ctx, s.database, s.native)
		}
		if err == nil || !committed {
			RemoveStagedDescription(s.database, createRequest.Command.ID)
		}
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("command_error", err)

		}
		result = createResult
	case MethodManifestQueue:
		var queueRequest ManifestCommandQueueRequest
		if err := json.Unmarshal(request.Payload, &queueRequest); err != nil {
			return nil, &ProtocolError{Code: "invalid_request", Message: "decode manifest queue command: " + err.Error()}

		}
		if queueRequest.Command.Type != CommandBlockerAdd {
			return nil, &ProtocolError{Code: "invalid_request", Message: "manifest queue command requires adding a blocker"}

		}
		s.domainMu.LockFor(request.Method)
		queueResult, err := s.database.ExecuteManifestCommandWithQueue(queueRequest.Command, queueRequest.Queue)
		if err == nil {
			err = MaterializeNativeWrites(ctx, s.database, s.native)
		}
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("command_error", err)

		}
		result = queueResult
	case MethodAddNote:
		var noteRequest AddNoteRequest
		if err := json.Unmarshal(request.Payload, &noteRequest); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		note, err := s.addNote(ctx, noteRequest)
		if err != nil {
			return nil, protocolErr("command_error", err)

		}
		result = note
	case MethodAttach:
		var attachRequest AttachRequest
		if err := json.Unmarshal(request.Payload, &attachRequest); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		note, err := s.attach(ctx, attachRequest)
		if err != nil {
			return nil, protocolErr("command_error", err)

		}
		result = note
	case MethodPlacementSources:
		value, err := s.database.PlacementSources()
		if err != nil {
			return nil, protocolErr("command_error", err)
		}
		result = value
	case MethodRememberPlacementSource:
		var source model.PlacementSource
		if err := json.Unmarshal(request.Payload, &source); err != nil {
			return nil, protocolErr("invalid_request", err)
		}
		s.domainMu.LockFor(request.Method)
		err := s.database.RememberPlacementSource(source)
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("command_error", err)
		}
		result = struct{}{}
	case MethodPlacementProfiles:
		value, err := s.database.PlacementProfiles()
		if err != nil {
			return nil, protocolErr("command_error", err)
		}
		result = value
	case MethodChangePlacementProfile:
		var command ChangePlacementProfileCommand
		if err := json.Unmarshal(request.Payload, &command); err != nil {
			return nil, protocolErr("invalid_request", err)
		}
		s.domainMu.LockFor(request.Method)
		value, err := s.database.ChangePlacementProfile(command)
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("command_error", err)
		}
		result = value
	case MethodAccounts:
		value, err := s.database.Accounts()
		if err != nil {
			return nil, protocolErr("command_error", err)
		}
		result = value
	case MethodChangeAccount:
		var command ChangeAccountCommand
		if err := json.Unmarshal(request.Payload, &command); err != nil {
			return nil, protocolErr("invalid_request", err)
		}
		s.domainMu.LockFor(request.Method)
		value, err := s.database.ChangeAccount(command)
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("command_error", err)
		}
		result = value
	case MethodAgentProfiles:
		value, err := s.database.AgentProfiles()
		if err != nil {
			return nil, protocolErr("command_error", err)

		}
		result = value
	case MethodChangeAgentProfile:
		var command ChangeAgentProfileCommand
		if err := json.Unmarshal(request.Payload, &command); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		s.domainMu.LockFor(request.Method)
		value, err := s.database.ChangeAgentProfile(command)
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("command_error", err)

		}
		result = value
	case MethodRepositoryEnvironment:
		var query RepositoryEnvironmentRequest
		if err := json.Unmarshal(request.Payload, &query); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		value, err := s.database.NamedEnvironment(query.Selector, query.Environment)
		if err != nil {
			return nil, protocolErr("repository_error", err)

		}
		result = value
	case MethodListEnvironments:
		var query RepositoryEnvironmentRequest
		if err := json.Unmarshal(request.Payload, &query); err != nil {
			return nil, protocolErr("invalid_request", err)
		}
		value, err := s.database.ListEnvironments(query.Selector)
		if err != nil {
			return nil, protocolErr("repository_error", err)
		}
		result = value
	case MethodPutEnvironmentSettings:
		var command PutEnvironmentSettingsCommand
		if err := json.Unmarshal(request.Payload, &command); err != nil {
			return nil, protocolErr("invalid_request", err)
		}
		s.domainMu.LockFor(request.Method)
		value, err := s.database.PutEnvironmentSettings(command)
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("repository_error", err)
		}
		result = value
	case MethodDeleteEnvironment:
		var command DeleteEnvironmentCommand
		if err := json.Unmarshal(request.Payload, &command); err != nil {
			return nil, protocolErr("invalid_request", err)
		}
		s.domainMu.LockFor(request.Method)
		err := s.database.DeleteEnvironment(command)
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("repository_error", err)
		}
		result = map[string]any{}
	case MethodSetRepositoryEnvironment:
		var command SetRepositoryEnvironmentCommand
		if err := json.Unmarshal(request.Payload, &command); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		s.domainMu.LockFor(request.Method)
		value, err := s.database.SetRepositoryEnvironment(command)
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("repository_error", err)

		}
		result = value
	case MethodRepositoryFiles, MethodRepositoryFileRead, MethodRepositoryFilePut, MethodRepositoryFileRemove:
		value, err := s.repositoryFile(request.Method, request.Payload)
		if err != nil {
			return nil, protocolErr("repository_error", err)

		}
		result = value
	case MethodEditItem:
		var editRequest EditItemRequest
		if err := json.Unmarshal(request.Payload, &editRequest); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		if err := s.validateUpstreamEdit(ctx, editRequest.Command); err != nil {
			return nil, protocolErr("invalid_request", err)
		}
		s.domainMu.LockFor(request.Method)
		editResult, err := s.editItem(editRequest)
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("command_error", err)

		}
		result = editResult
	case MethodManifestCommand:
		var command ManifestCommand
		if err := json.Unmarshal(request.Payload, &command); err != nil {
			return nil, &ProtocolError{Code: "invalid_request", Message: "decode manifest command: " + err.Error()}

		}
		if command.Type == CommandEdit && command.Edit != nil && command.Edit.DescriptionDigest != "" {
			return nil, &ProtocolError{Code: "invalid_request", Message: "description edits require edit_item"}

		}
		if err := s.validateUpstreamEdit(ctx, command); err != nil {
			return nil, protocolErr("invalid_request", err)
		}
		s.domainMu.LockFor(request.Method)
		commandResult, err := s.database.ExecuteManifestCommand(command)
		if err == nil {
			err = MaterializeNativeWrites(ctx, s.database, s.native)
		}
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("command_error", err)

		}
		result = commandResult
	case MethodRepositoryStatus, MethodRepositorySync:
		operationCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		var value any
		var operationErr error
		if request.Method == MethodRepositoryStatus {
			var query RepositoryStatusRequest
			if err := json.Unmarshal(request.Payload, &query); err != nil {
				return nil, protocolErr("invalid_request", err)

			}
			value, operationErr = s.repositoryStatus(operationCtx, query)
		} else {
			var command RepositorySyncRequest
			if err := json.Unmarshal(request.Payload, &command); err != nil {
				return nil, protocolErr("invalid_request", err)

			}
			value, operationErr = s.repositorySync(operationCtx, command)
		}
		if operationErr != nil {
			return nil, protocolErr("repository_error", operationErr)

		}
		result = value
	case MethodSetRepositoryUpstream:
		var command SetRepositoryUpstreamCommand
		if err := json.Unmarshal(request.Payload, &command); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		operationCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		value, err := s.setRepositoryUpstream(operationCtx, command)
		if err != nil {
			return nil, protocolErr("repository_error", err)

		}
		result = value
	case MethodRepositorySettings:
		var query RepositorySettingsRequest
		if err := json.Unmarshal(request.Payload, &query); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		value, err := s.database.RepositorySettings(query.Selector)
		if err != nil {
			return nil, protocolErr("repository_error", err)

		}
		result = value
	case MethodSetRepositorySetting:
		var command SetRepositorySettingCommand
		if err := json.Unmarshal(request.Payload, &command); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		s.domainMu.LockFor(request.Method)
		value, err := s.database.SetRepositorySetting(command, s.repositorySettingsRegistry)
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("repository_error", err)

		}
		result = value
	case MethodRenameRepository:
		var command RenameRepositoryCommand
		if err := json.Unmarshal(request.Payload, &command); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		s.domainMu.LockFor(request.Method)
		renamed, err := s.database.RenameRepository(command)
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("repository_error", err)

		}
		result = renamed
	case MethodSetRepositoryArchived:
		var command SetRepositoryArchivedCommand
		if err := json.Unmarshal(request.Payload, &command); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		s.domainMu.LockFor(request.Method)
		value, err := s.database.SetRepositoryArchived(command)
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("repository_error", err)

		}
		result = value
	case MethodListRepositories:
		repositories, err := s.database.ListRepositories()
		if err != nil {
			return nil, protocolErr("database_error", err)

		}
		var query listRepositoriesQuery
		if err := json.Unmarshal(request.Payload, &query); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		if query.SkipArchived {
			repositories = slices.DeleteFunc(repositories, func(repo model.OwnedRepository) bool { return repo.Archived })
		}
		if query.ObserveUpstream {
			views := make([]RepositoryView, 0, len(repositories))
			for _, repo := range repositories {
				view, err := s.database.repositoryView(ctx, repo)
				if err != nil {
					return nil, protocolErr("repository_error", err)

				}
				views = append(views, view)
			}
			result = views
		} else {
			result = repositories
		}
	case MethodRepositorySource:
		var query RepositorySourceRequest
		if err := json.Unmarshal(request.Payload, &query); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		value, err := s.database.RepositorySource(ctx, query)
		if err != nil {
			return nil, protocolErr("repository_error", err)

		}
		result = value
	case MethodRegisterRepository:
		var command RegisterRepositoryCommand
		if err := json.Unmarshal(request.Payload, &command); err != nil {
			return nil, protocolErr("invalid_request", err)

		}
		path, err := model.OwnedRepositoryGitDir(s.dataRoot, command.Repository.ID)
		if err == nil {
			inspectionCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			err = gitpkg.New("git").ValidateOwnedBare(inspectionCtx, path, command.Repository.IntegrationBranch)
			cancel()
		}
		if err != nil {
			return nil, protocolErr("repository_error", err)

		}
		s.domainMu.LockFor(request.Method)
		registered, err := s.database.RegisterRepository(command)
		s.domainMu.Unlock()
		if err != nil {
			return nil, protocolErr("repository_error", err)

		}
		result = registered
	case MethodListManifests:
		manifests, err := s.database.ListManifests()
		if err != nil {
			return nil, protocolErr("database_error", err)

		}
		database, err := s.database.Status()
		if err != nil {
			return nil, protocolErr("database_error", err)

		}
		projection := ProjectionMetadata{Revision: database.GlobalSequence, Source: "daemon-canonical", ObservedAt: time.Now().UTC(), Fresh: true, Warnings: []string{}}
		result = ManifestProjectionResult{Projection: projection, Manifests: manifests}
	default:
		return nil, &ProtocolError{Code: "unknown_method", Message: "unknown coordinator method " + request.Method}

	}
	return result, nil
}

func (s *Server) status() (Status, error) {
	database, err := s.database.Status()
	if err != nil {
		return Status{}, err
	}
	s.importMu.RLock()
	lastConversationImport := s.lastConversationImport
	s.importMu.RUnlock()
	return Status{ProtocolVersion: ProtocolVersion, BuildIdentity: s.buildIdentity, PID: os.Getpid(), StartedAt: s.startedAt.Format(time.RFC3339Nano), DataRoot: s.dataRoot, SocketPath: s.socketPath, Access: AccessOperator, Managed: s.managed, Database: database, ConversationImport: lastConversationImport}, nil
}

func (s *Server) writeError(conn io.Writer, id, code, message string) {
	_ = json.NewEncoder(conn).Encode(Response{ProtocolVersion: ProtocolVersion, BuildIdentity: s.buildIdentity, ID: id, Error: &ProtocolError{Code: code, Message: message}})
}

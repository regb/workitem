package agentdriver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	driverprotocol "github.com/regb/workitem/agentdriver/protocol"
	"github.com/regb/workitem/internal/model"
)

type Client struct {
	Driver string
	Path   string
	Args   []string
	Env    []string
}

func (c Client) request(ctx context.Context, operation, agent string, config json.RawMessage, conversation driverprotocol.ConversationRequest) (driverprotocol.ConversationResponse, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
	}
	request := driverprotocol.Request{ProtocolVersion: driverprotocol.Version, Driver: c.Driver, Operation: operation, Agent: agent, Config: config, Conversation: &conversation}
	env := c.Env
	if env == nil {
		env = os.Environ()
	}
	response, err := RunOperation(ctx, c.Path, c.Args, request, env)
	if err != nil {
		return driverprotocol.ConversationResponse{}, err
	}
	if response.Conversation == nil {
		return driverprotocol.ConversationResponse{}, fmt.Errorf("driver %q omitted its conversation response", c.Driver)
	}
	return *response.Conversation, nil
}

// DiscoverConfig asks the driver for installed profiles without acquiring a
// conversation. Older drivers may reject this optional operation.
func (c Client) DiscoverConfig(ctx context.Context) (driverprotocol.ConfigDiscoveryResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	env := c.Env
	if env == nil {
		env = os.Environ()
	}
	response, err := RunOperation(ctx, c.Path, c.Args, driverprotocol.Request{ProtocolVersion: driverprotocol.Version, Driver: c.Driver, Operation: driverprotocol.OperationConfigDiscover}, env)
	if err != nil {
		return driverprotocol.ConfigDiscoveryResult{}, err
	}
	if response.ConfigDiscovery == nil {
		return driverprotocol.ConfigDiscoveryResult{}, fmt.Errorf("driver %q omitted config.discover response", c.Driver)
	}
	return *response.ConfigDiscovery, nil
}

// ValidateConfig fails closed for drivers that do not implement config.validate.
func (c Client) ValidateConfig(ctx context.Context, agent string, config json.RawMessage) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	env := c.Env
	if env == nil {
		env = os.Environ()
	}
	response, err := RunOperation(ctx, c.Path, c.Args, driverprotocol.Request{ProtocolVersion: driverprotocol.Version, Driver: c.Driver, Operation: driverprotocol.OperationConfigValidate, Agent: agent, Config: config}, env)
	if err != nil {
		return err
	}
	if response.ConfigValidation == nil || !response.ConfigValidation.Valid {
		return fmt.Errorf("driver %q did not acknowledge config.validate; update the driver", c.Driver)
	}
	return nil
}

// ModelCatalog lists the models and reasoning levels a profile can use.
func (c Client) ModelCatalog(ctx context.Context, agent string, config json.RawMessage) (driverprotocol.ModelCatalog, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	env := c.Env
	if env == nil {
		env = os.Environ()
	}
	response, err := RunOperation(ctx, c.Path, c.Args, driverprotocol.Request{ProtocolVersion: driverprotocol.Version, Driver: c.Driver, Operation: driverprotocol.OperationConfigModels, Agent: agent, Config: config}, env)
	if err != nil {
		return driverprotocol.ModelCatalog{}, err
	}
	if response.ModelCatalog == nil {
		return driverprotocol.ModelCatalog{}, fmt.Errorf("driver %q omitted config.models", c.Driver)
	}
	return *response.ModelCatalog, nil
}

// RuntimeModes asks what each runtime mode of a profile offers. It is
// stateless; drivers that predate the operation return an error.
func (c Client) RuntimeModes(ctx context.Context, agent string, config json.RawMessage) (driverprotocol.RuntimeModes, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	env := c.Env
	if env == nil {
		env = os.Environ()
	}
	response, err := RunOperation(ctx, c.Path, c.Args, driverprotocol.Request{ProtocolVersion: driverprotocol.Version, Driver: c.Driver, Operation: driverprotocol.OperationRuntimeModes, Agent: agent, Config: config}, env)
	if err != nil {
		return driverprotocol.RuntimeModes{}, err
	}
	if response.RuntimeModes == nil {
		return driverprotocol.RuntimeModes{}, fmt.Errorf("driver %q omitted runtime.modes", c.Driver)
	}
	if err := response.RuntimeModes.Validate(); err != nil {
		return driverprotocol.RuntimeModes{}, fmt.Errorf("driver %q: %w", c.Driver, err)
	}
	return *response.RuntimeModes, nil
}

func (c Client) ConversationCapabilities(ctx context.Context) (driverprotocol.ConversationCapabilities, error) {
	response, err := c.request(ctx, driverprotocol.OperationConversationCapabilities, "", nil, driverprotocol.ConversationRequest{})
	if err != nil {
		return driverprotocol.ConversationCapabilities{}, err
	}
	if response.Capabilities == nil {
		return driverprotocol.ConversationCapabilities{}, fmt.Errorf("driver %q omitted its conversation capabilities", c.Driver)
	}
	return *response.Capabilities, nil
}

// InvokeModel sends one prompt to the model the config names and returns its
// answer and what it used: a bare model call that never touches a
// conversation or workspace.
func (c Client) InvokeModel(ctx context.Context, agent string, config json.RawMessage, request driverprotocol.ModelInvokeRequest) (driverprotocol.ModelInvokeResult, error) {
	if err := request.Validate(); err != nil {
		return driverprotocol.ModelInvokeResult{}, err
	}
	// The driver bounds the model's own process; this covers its startup.
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	env := c.Env
	if env == nil {
		env = os.Environ()
	}
	response, err := RunOperation(ctx, c.Path, c.Args, driverprotocol.Request{ProtocolVersion: driverprotocol.Version, Driver: c.Driver, Operation: driverprotocol.OperationModelInvoke, Agent: agent, Config: config, Invoke: &request}, env)
	if err != nil {
		return driverprotocol.ModelInvokeResult{}, err
	}
	if response.Invoke == nil {
		return driverprotocol.ModelInvokeResult{}, fmt.Errorf("driver %q omitted its model answer", c.Driver)
	}
	c.billUsage(response.Invoke.Usage)
	return *response.Invoke, nil
}

// billUsage names the providers of usage records as accounts do.
func (c Client) billUsage(records []driverprotocol.UsageRecord) {
	for i := range records {
		records[i].Provider = BillingProvider(c.Driver, records[i].Provider)
	}
}

func (c Client) NewConversation(ctx context.Context, id, agent string, config json.RawMessage) (model.Conversation, error) {
	response, err := c.request(ctx, driverprotocol.OperationConversationCreate, agent, config, driverprotocol.ConversationRequest{ID: id})
	if err != nil {
		return model.Conversation{}, err
	}
	return model.Conversation{Driver: c.Driver, ID: response.Conversation.ID, Locator: response.Conversation.Locator, Format: response.Conversation.Format}, nil
}

func (c Client) ConversationCWD(ctx context.Context, path string) (string, error) {
	response, err := c.request(ctx, driverprotocol.OperationConversationCWD, "", nil, driverprotocol.ConversationRequest{Path: path})
	return response.CWD, err
}

func (c Client) ForkConversation(ctx context.Context, sourcePath, targetPath, targetCWD string) error {
	_, err := c.request(ctx, driverprotocol.OperationConversationFork, "", nil, driverprotocol.ConversationRequest{SourcePath: sourcePath, TargetPath: targetPath, TargetCWD: targetCWD})
	return err
}

func (c Client) ObserveConversation(ctx context.Context, conversation model.Conversation, path string, now time.Time) (driverprotocol.ConversationObservation, []string, error) {
	wire := driverprotocol.Conversation{ID: conversation.ID, Locator: conversation.NativeLocator(), Format: conversation.Format}
	response, err := c.request(ctx, driverprotocol.OperationConversationObserve, "", nil, driverprotocol.ConversationRequest{Conversation: wire, Path: path, Now: now})
	if err != nil {
		return driverprotocol.ConversationObservation{}, nil, err
	}
	if response.Observation == nil {
		return driverprotocol.ConversationObservation{}, response.Warnings, fmt.Errorf("driver %q omitted its conversation observation", c.Driver)
	}
	return *response.Observation, response.Warnings, nil
}

// DecodeConversation reads native lines: the response's facts, which lines
// it understood, and the token usage they report.
func (c Client) DecodeConversation(ctx context.Context, conversation model.Conversation, lineNumbers []uint64, lines [][]byte) (driverprotocol.ConversationResponse, error) {
	response, err := c.request(ctx, driverprotocol.OperationConversationDecode, "", nil, driverprotocol.ConversationRequest{Conversation: driverprotocol.Conversation{ID: conversation.ID, Locator: conversation.NativeLocator(), Format: conversation.Format}, LineNumbers: lineNumbers, Lines: lines})
	c.billUsage(response.Usage)
	return response, err
}

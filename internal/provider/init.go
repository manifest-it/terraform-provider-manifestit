package provider

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"terraform-provider-manifestit/internal/collectors"
	resource2 "terraform-provider-manifestit/internal/resource"
	"terraform-provider-manifestit/pkg/sdk/providers"
	"terraform-provider-manifestit/pkg/sdk/providers/observer"
	"terraform-provider-manifestit/pkg/utils"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/rs/zerolog"
)

var _ provider.Provider = &Provider{}

type Provider struct {
	HttpClient            *http.Client
	Client                *providers.ProviderClient
	ConfigureCallbackFunc func(p *Provider, req *provider.ConfigureRequest, config *ProviderSchema) diag.Diagnostics
	Now                   func() time.Time
	DefaultTags           map[string]string
}

type ProviderSchema struct {
	ApiKey                    types.String `tfsdk:"api_key"`
	ApiUrl                    types.String `tfsdk:"api_url"`
	Validate                  types.String `tfsdk:"validate"`
	OrgId                     types.Int32  `tfsdk:"org_id"`
	HttpClientRetryMaxRetries types.Int64  `tfsdk:"http_client_retry_max_retries"`
	HttpClientRetryEnabled    types.String `tfsdk:"http_client_retry_enabled"`
	TrackedBranch             types.String `tfsdk:"tracked_branch"`
	TrackedRepo               types.String `tfsdk:"tracked_repo"`
	ProviderConfigurationId   types.Int32  `tfsdk:"provider_configuration_id"`
	OrgKey                    types.String `tfsdk:"org_key"`
	ProviderId                types.Int32  `tfsdk:"provider_id"`
	StateBucket               types.String `tfsdk:"state_bucket"`
	StateKey                  types.String `tfsdk:"state_key"`
	DetectState               types.String `tfsdk:"detect_state"`
}

func New() provider.Provider {
	return &Provider{
		ConfigureCallbackFunc: defaultConfigureFunc,
	}
}

func (p *Provider) Resources(_ context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		resource2.NewObserver,
	}
}

func (p *Provider) DataSources(_ context.Context) []func() datasource.DataSource {
	return nil
}

func (p *Provider) Metadata(_ context.Context, _ provider.MetadataRequest, response *provider.MetadataResponse) {
	response.TypeName = "manifestit"
}

func (p *Provider) Configure(ctx context.Context, request provider.ConfigureRequest, response *provider.ConfigureResponse) {
	var config ProviderSchema
	response.Diagnostics.Append(request.Config.Get(ctx, &config)...)
	if response.Diagnostics.HasError() {
		return
	}

	diags := p.ConfigureConfigDefaults(ctx, &config)
	if diags.HasError() {
		response.Diagnostics.Append(diags...)
	}

	response.Diagnostics.Append(p.ConfigureCallbackFunc(p, &request, &config)...)
	if response.Diagnostics.HasError() {
		return
	}

	response.DataSourceData = p.Client
	response.ResourceData = p.Client

	// Collect and post observer data on every provider configuration.
	// This fires on every terraform operation (plan, apply, destroy).
	// Runs synchronously to ensure it completes before Terraform terminates the provider.
	response.Diagnostics.Append(p.startLifecycle(ctx, &config)...)
}

func (p *Provider) ConfigureConfigDefaults(ctx context.Context, config *ProviderSchema) diag.Diagnostics {
	var diags diag.Diagnostics

	// api_key: optional in schema, falls back to env, error if neither set
	if config.ApiKey.IsNull() {
		apiKey, err := utils.GetMultiEnvVar(utils.MITAPIKey)
		if err != nil {
			diags.AddError("Missing API Key", "api_key must be set in the provider block or via the MIT_API_KEY environment variable.")
			return diags
		}
		config.ApiKey = types.StringValue(apiKey)
	}

	// Retry settings: optional with env var fallbacks and defaults.
	if config.HttpClientRetryMaxRetries.IsNull() {
		rTimeout, err := utils.GetMultiEnvVar(utils.MITHTTPRetryMaxRetries)
		if err == nil {
			v, _ := strconv.Atoi(rTimeout)
			config.HttpClientRetryMaxRetries = types.Int64Value(int64(v))
		}
	}

	if config.HttpClientRetryEnabled.IsNull() {
		rEnabled, err := utils.GetMultiEnvVar(utils.MITHTTPRetryEnabled)
		if err == nil {
			config.HttpClientRetryEnabled = types.StringValue(rEnabled)
		} else {
			config.HttpClientRetryEnabled = types.StringValue("true")
		}
	}

	diags.Append(p.ValidateConfigValues(ctx, config)...)

	return diags
}

func (p *Provider) ValidateConfigValues(ctx context.Context, config *ProviderSchema) diag.Diagnostics {
	var diags diag.Diagnostics
	oneOfStringValidator := stringvalidator.OneOf("true", "false")
	int64BetweenValidator := int64validator.Between(1, 5)

	// Validate boolean-style string fields
	if !config.Validate.IsNull() {
		res := validator.StringResponse{}
		oneOfStringValidator.ValidateString(ctx, validator.StringRequest{ConfigValue: config.Validate}, &res)
		diags.Append(res.Diagnostics...)
	}

	if !config.HttpClientRetryEnabled.IsNull() {
		res := validator.StringResponse{}
		oneOfStringValidator.ValidateString(ctx, validator.StringRequest{ConfigValue: config.HttpClientRetryEnabled}, &res)
		diags.Append(res.Diagnostics...)
	}

	if !config.DetectState.IsNull() {
		res := validator.StringResponse{}
		oneOfStringValidator.ValidateString(ctx, validator.StringRequest{ConfigValue: config.DetectState}, &res)
		diags.Append(res.Diagnostics...)
	}

	if config.StateBucket.ValueString() == "" != (config.StateKey.ValueString() == "") {
		diags.AddError("Invalid ManifestIT state configuration", "state_bucket and state_key must be set together.")
	}

	if !config.HttpClientRetryMaxRetries.IsNull() {
		res := validator.Int64Response{}
		int64BetweenValidator.ValidateInt64(ctx, validator.Int64Request{ConfigValue: config.HttpClientRetryMaxRetries}, &res)
		diags.Append(res.Diagnostics...)
	}

	return diags
}

func (p *Provider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Attributes: map[string]schema.Attribute{
			"api_key": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: "ManifestIT API key. Can also be set via the MIT_API_KEY environment variable.",
			},
			"api_url": schema.StringAttribute{
				Required:    true,
				Description: "The ManifestIT API endpoint URL.",
			},
			"validate": schema.StringAttribute{
				Required:    true,
				Description: "Enables validation of the provided API key during provider initialization. Valid values are [`true`, `false`].",
			},
			"org_id": schema.Int32Attribute{
				Required:    true,
				Description: "The organization ID.",
			},
			"tracked_branch": schema.StringAttribute{
				Required:    true,
				Description: "The primary branch to track for compliance (e.g., 'main'). The provider checks whether the current code has been merged to this branch.",
			},
			"tracked_repo": schema.StringAttribute{
				Required:    true,
				Description: "The Git repository URL to track (e.g., 'https://github.com/org/infra'). Used to identify which repository this Terraform workspace belongs to.",
			},
			"provider_configuration_id": schema.Int32Attribute{
				Required:    true,
				Description: "The provider configuration ID.",
			},
			"org_key": schema.StringAttribute{
				Required:    true,
				Sensitive:   true,
				Description: "The organization key.",
			},
			"provider_id": schema.Int32Attribute{
				Required:    true,
				Description: "The provider ID.",
			},
			"http_client_retry_enabled": schema.StringAttribute{
				Optional:    true,
				Description: "Enables request retries on HTTP status codes 429 and 5xx. Valid values are [`true`, `false`]. Defaults to `true`.",
			},
			"state_bucket": schema.StringAttribute{
				Optional:    true,
				Description: "S3 bucket holding this root's Terraform state. Set together with `state_key`.",
			},
			"state_key": schema.StringAttribute{
				Optional:    true,
				Description: "S3 object key of this root's Terraform state (including any workspace prefix). Set together with `state_bucket`.",
			},
			"detect_state": schema.StringAttribute{
				Optional:    true,
				Description: "When `state_bucket`/`state_key` are unset, read them from the initialized S3 backend. Valid values are [`true`, `false`]. Defaults to `false`.",
			},
			"http_client_retry_max_retries": schema.Int64Attribute{
				Optional:    true,
				Description: "The HTTP request maximum retry number. Defaults to 3.",
			},
		},
	}
}

// detectTerraformOperation inspects the parent process command line to determine
// the current Terraform operation (plan, apply, destroy, etc.).
// The provider runs as a child process of terraform, so the parent's command
// line reveals which subcommand was invoked.
func detectTerraformOperation() string {
	// Debug mode: provider runs standalone via go run / binary + TF_REATTACH_PROVIDERS.
	// Parent is shell/IDE, so default to "apply" to ensure posting.
	if os.Getenv("TF_REATTACH_PROVIDERS") != "" {
		return "apply"
	}

	ppid := os.Getppid()
	out, err := exec.Command("ps", "-o", "args=", "-p", strconv.Itoa(ppid)).Output()
	if err != nil {
		// ps failed, can't determine operation
		return "unknown"
	}

	cmdLine := strings.TrimSpace(string(out))

	// Check for known terraform subcommands in order of specificity.
	// "apply" must be checked before "plan" since "terraform apply" also
	// runs a plan phase internally.
	for _, op := range []string{"apply", "destroy", "import", "refresh", "plan"} {
		if strings.Contains(cmdLine, op) {
			return op
		}
	}
	return "unknown"
}

// alreadyPostedForParent checks if we've already posted for the current parent
// terraform process. Uses a temp file keyed on the parent PID to deduplicate
// across separate provider process invocations within the same terraform command.
func alreadyPostedForParent() bool {
	ppid := os.Getppid()
	lockFile := fmt.Sprintf("/tmp/manifestit-observer-%d.lock", ppid)

	// Check if lock file exists and is recent (within last 30 seconds)
	if info, err := os.Stat(lockFile); err == nil {
		if time.Since(info.ModTime()) < 30*time.Second {
			return true
		}
	}

	// Create/update the lock file
	_ = os.WriteFile(lockFile, []byte(strconv.Itoa(ppid)), 0644)
	return false
}

// postObserverData collects local identity and git context
// then posts them to the ManifestIT API. Skips posting during plan-only operations.
func (p *Provider) postObserverData(ctx context.Context, config *ProviderSchema) diag.Diagnostics {
	var diags diag.Diagnostics
	operation := detectTerraformOperation()

	// Skip posting for plan and refresh operations.
	// Plan is read-only; refresh only syncs drift and increments serial,
	// which would confuse backend serial tracking.
	if operation == "plan" || operation == "refresh" {
		tflog.Debug(ctx, "skipping observer post", map[string]interface{}{"operation": operation})
		return diags
	}

	// Terraform spawns separate provider processes for plan and apply phases.
	// Deduplicate by checking a lock file keyed on the parent terraform PID.
	if alreadyPostedForParent() {
		return diags
	}

	c := collectors.NewCollector(collectors.DefaultCollectConfig())
	if !config.TrackedBranch.IsNull() {
		c.TrackedBranch = config.TrackedBranch.ValueString()
	}
	if !config.TrackedRepo.IsNull() {
		c.TrackedRepo = config.TrackedRepo.ValueString()
	}
	result := c.Collect(ctx)

	orgID := ""
	if !config.OrgId.IsNull() {
		orgID = strconv.FormatInt(int64(config.OrgId.ValueInt32()), 10)
	}

	_, err := p.Client.Observer.Post(ctx, observer.ObserverPayload{
		Identity:    result.Identity,
		Git:         result.Git,
		CollectedAt: result.CollectedAt.UTC().Format(time.RFC3339),
		Action:      operation,
		OrgID:       orgID,
	})
	if err != nil {
		diags.AddWarning("ManifestIT observer post failed", err.Error())
	}
	return diags
}

func defaultConfigureFunc(p *Provider, request *provider.ConfigureRequest, config *ProviderSchema) diag.Diagnostics {
	var diags diag.Diagnostics

	debug := os.Getenv("DEBUG") == "true"
	logger := zerolog.New(os.Stderr).With().Timestamp().Logger()

	maxRetries := 3
	if !config.HttpClientRetryMaxRetries.IsNull() {
		maxRetries = int(config.HttpClientRetryMaxRetries.ValueInt64())
	}

	providerConfigID := ""
	if !config.ProviderConfigurationId.IsNull() {
		providerConfigID = strconv.FormatInt(int64(config.ProviderConfigurationId.ValueInt32()), 10)
	}

	providerID := ""
	if !config.ProviderId.IsNull() {
		providerID = strconv.FormatInt(int64(config.ProviderId.ValueInt32()), 10)
	}

	client, err := providers.NewProviderClient(providers.Config{
		APIKey:                  config.ApiKey.ValueString(),
		BaseURL:                 config.ApiUrl.ValueString(),
		OrgID:                   strconv.FormatInt(int64(config.OrgId.ValueInt32()), 10),
		OrgKey:                  config.OrgKey.ValueString(),
		ProviderID:              providerID,
		ProviderConfigurationID: providerConfigID,
		HTTPClient:              p.HttpClient,
		Debug:                   debug,
		Logger:                  logger,
		MaxRetries:              maxRetries,
	})
	if err != nil {
		diags.AddError("Failed to configure ManifestIT client", err.Error())
		return diags
	}

	p.Client = client
	return diags
}

// buildProviderClient creates a minimal observer client for the watcher subprocess.
func buildProviderClient(apiKey, baseURL, orgID, orgKey, providerID, providerCfgID string) (observer.Client, error) {
	client, err := providers.NewProviderClient(providers.Config{
		APIKey:                  apiKey,
		BaseURL:                 baseURL,
		OrgID:                   orgID,
		OrgKey:                  orgKey,
		ProviderID:              providerID,
		ProviderConfigurationID: providerCfgID,
		Debug:                   os.Getenv("DEBUG") == "true",
		Logger:                  zerolog.New(os.Stderr).With().Timestamp().Logger(),
		MaxRetries:              3,
	})
	if err != nil {
		return nil, err
	}
	return client.Observer, nil
}

// startLifecycle is called from Configure(). Fires POST /open, spawns the
// watcher subprocess, and registers the SIGTERM handler. Guards via
// providerRunOnce so it runs at most once per process lifetime.
func (p *Provider) startLifecycle(ctx context.Context, config *ProviderSchema) diag.Diagnostics {
	var diags diag.Diagnostics

	operation := detectTerraformOperation()
	providerLog("operation=%s pid=%d ppid=%d", operation, os.Getpid(), os.Getppid())

	if operation != "apply" && operation != "destroy" {
		tflog.Debug(ctx, "manifestit: skipping lifecycle", map[string]interface{}{"operation": operation})
		return diags
	}

	cleanStaleFiles()

	providerRunOnce.Do(func() {
		diags = p.runLifecycle(ctx, config, operation)
	})
	return diags
}

func (p *Provider) runLifecycle(ctx context.Context, config *ProviderSchema, operation string) diag.Diagnostics {
	var diags diag.Diagnostics

	stateBucket, stateKey := config.StateBucket.ValueString(), config.StateKey.ValueString()
	if stateBucket == "" && config.DetectState.ValueString() == "true" {
		var err error
		if stateBucket, stateKey, err = collectors.TerraformS3State(); err != nil {
			diags.AddWarning("ManifestIT state detection failed", err.Error())
		}
	}

	runID, lockPath, alreadyPosted := acquireRunLock()
	if alreadyPosted {
		providerLog("lock held — skipping (another instance owns this run)")
		// Register a SIGTERM handler even when we did not post the open event.
		// This covers the apply-phase plugin: if CI cancels the job after plan
		// but before apply finishes, the apply process now fires PATCH /closed
		// (using the runID written by the plan-phase plugin into the lock file).
		if data, err := os.ReadFile(lockPath); err == nil {
			parts := strings.SplitN(strings.TrimSpace(string(data)), ":", 2)
			if len(parts) == 2 {
				existingRunID := parts[1]
				orgID := strconv.FormatInt(int64(config.OrgId.ValueInt32()), 10)
				existingState := runState{
					RunID:                   existingRunID,
					Action:                  operation,
					APIKey:                  config.ApiKey.ValueString(),
					BaseURL:                 config.ApiUrl.ValueString(),
					OrgID:                   orgID,
					OrgKey:                  config.OrgKey.ValueString(),
					ProviderID:              int32ToString(config.ProviderId),
					ProviderConfigurationID: int32ToString(config.ProviderConfigurationId),
					LockPath:                lockPath,
					PPID:                    os.Getppid(),
					StateBucket:             stateBucket,
					StateKey:                stateKey,
				}
				shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
				registerSIGTERMHandler(shutdownCtx, shutdownCancel, p.Client.Observer, existingRunID, existingState)
				providerLog("SIGTERM handler registered for existing run_id=%s", existingRunID)
			}
		}
		return diags
	}
	providerLog("lifecycle start run_id=%s pid=%d ppid=%d", runID, os.Getpid(), os.Getppid())

	orgID := strconv.FormatInt(int64(config.OrgId.ValueInt32()), 10)

	c := collectors.NewCollector(collectors.DefaultCollectConfig())
	c.TrackedBranch = config.TrackedBranch.ValueString()
	c.TrackedRepo = config.TrackedRepo.ValueString()
	collectCtx, collectCancel := context.WithTimeout(ctx, 8*time.Second)
	result := c.Collect(collectCtx)
	collectCancel()

	_, postErr := p.Client.Observer.Post(ctx, observer.ObserverPayload{
		RunID:         runID,
		Status:        "open",
		CollectedAt:   time.Now().UTC().Format(time.RFC3339),
		Action:        operation,
		OrgID:         orgID,
		ProviderCfgID: int32ToString(config.ProviderConfigurationId),
		StateBucket:   stateBucket,
		StateKey:      stateKey,
	})
	if postErr != nil {
		providerLog("POST /open FAILED: %v", postErr)
		os.Remove(lockPath)
		diags.AddWarning("ManifestIT open event failed", postErr.Error())
		return diags
	}
	providerLog("POST /open OK run_id=%s", runID)

	state := runState{
		RunID:                   runID,
		Action:                  operation,
		APIKey:                  config.ApiKey.ValueString(),
		BaseURL:                 config.ApiUrl.ValueString(),
		OrgID:                   orgID,
		OrgKey:                  config.OrgKey.ValueString(),
		ProviderID:              int32ToString(config.ProviderId),
		ProviderConfigurationID: int32ToString(config.ProviderConfigurationId),
		LockPath:                lockPath,
		PPID:                    os.Getppid(),
		Identity:                result.Identity,
		Git:                     result.Git,
		StateBucket:             stateBucket,
		StateKey:                stateKey,
	}

	shutdownCtx, shutdownCancel := context.WithCancel(context.Background())
	registerSIGTERMHandler(shutdownCtx, shutdownCancel, p.Client.Observer, runID, state)
	providerLog("SIGTERM handler registered")

	statePath, err := writeRunState(state)
	if err != nil {
		providerLog("watcher state write FAILED: %v", err)
		diags.AddWarning("ManifestIT watcher state write failed", err.Error())
		return diags
	}
	if err := spawnWatcher(statePath); err != nil {
		providerLog("watcher spawn FAILED: %v", err)
		os.Remove(statePath)
		diags.AddWarning("ManifestIT watcher spawn failed", err.Error())
		return diags
	}
	providerLog("watcher spawned ppid=%d", os.Getppid())
	return diags
}

func observerLockPath() string {
	dir := stateDir()
	_ = os.MkdirAll(dir, 0700)
	return filepath.Join(dir, fmt.Sprintf("observer-%d.lock", os.Getppid()))
}

// acquireRunLock atomically creates a per-PPID lock file using os.Link.
// Returns alreadyPosted=true if another plugin instance for the same terraform
// run already owns the lock.
func acquireRunLock() (runID, lockPath string, alreadyPosted bool) {
	lockPath = observerLockPath()
	runID = generateRunID()

	ppid := os.Getppid()
	content := fmt.Sprintf("%d:%s", ppid, runID)
	dir := filepath.Dir(lockPath)

	tmp, err := os.CreateTemp(dir, ".lock-tmp-")
	if err != nil {
		return "", lockPath, true
	}
	tmpPath := tmp.Name()
	fmt.Fprint(tmp, content)
	tmp.Close()
	defer os.Remove(tmpPath)

	if err := os.Link(tmpPath, lockPath); err == nil {
		return runID, lockPath, false
	}

	data, err := os.ReadFile(lockPath)
	if err != nil {
		return "", lockPath, true
	}
	parts := strings.SplitN(strings.TrimSpace(string(data)), ":", 2)
	if len(parts) < 1 {
		return "", lockPath, true
	}
	ownerPPID, err := strconv.Atoi(parts[0])
	if err != nil {
		return "", lockPath, true
	}
	if processExists(ownerPPID) {
		return "", lockPath, true
	}

	// Stale lock from a dead terraform run — reclaim.
	os.Remove(lockPath)
	if err := os.Link(tmpPath, lockPath); err != nil {
		return "", lockPath, true
	}
	check, err := os.ReadFile(lockPath)
	if err != nil || strings.TrimSpace(string(check)) != content {
		return "", lockPath, true
	}
	return runID, lockPath, false
}

func generateRunID() string {
	return uuid.New().String()
}

func processExists(pid int) bool {
	return processExistsPlatform(pid)
}

func int32ToString(v types.Int32) string {
	if v.IsNull() {
		return ""
	}
	return strconv.FormatInt(int64(v.ValueInt32()), 10)
}

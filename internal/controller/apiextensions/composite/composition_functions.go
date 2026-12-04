/*
Copyright 2022 The Crossplane Authors.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use
this file except in compliance with the License. You may obtain a copy of the
License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed
under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR
CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package composite

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"sort"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	corev1 "k8s.io/api/core/v1"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane/crossplane-runtime/v2/pkg/errors"
	"github.com/crossplane/crossplane-runtime/v2/pkg/event"
	"github.com/crossplane/crossplane-runtime/v2/pkg/meta"
	"github.com/crossplane/crossplane-runtime/v2/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/unstructured/composed"
	"github.com/crossplane/crossplane-runtime/v2/pkg/resource/unstructured/composite"
	"github.com/crossplane/crossplane-runtime/v2/pkg/xcrd"

	v1 "github.com/crossplane/crossplane/apis/v2/apiextensions/v1"
	xpv2 "github.com/crossplane/crossplane/apis/v2/core/v2"
	"github.com/crossplane/crossplane/v2/internal/controller/apiextensions/composite/dependency"
	"github.com/crossplane/crossplane/v2/internal/controller/apiextensions/composite/step"
	"github.com/crossplane/crossplane/v2/internal/names"
	"github.com/crossplane/crossplane/v2/internal/ssa"
	"github.com/crossplane/crossplane/v2/internal/xfn"
	fnv1 "github.com/crossplane/crossplane/v2/proto/fn/v1"
)

// Error strings.
const (
	errFetchXRConnectionDetails = "cannot fetch composite resource connection details"
	errGetExistingCDs           = "cannot get existing composed resources"
	errBuildObserved            = "cannot build observed state for RunFunctionRequest"
	errGarbageCollectCDs        = "cannot garbage collect composed resources that are no longer desired"
	errApplyXRRefs              = "cannot update composed resource references"
	errApplyXRStatus            = "cannot apply composite resource status"
	errAnonymousCD              = "encountered composed resource without required \"" + xcrd.AnnotationKeyCompositionResourceName + "\" annotation"
	errUnmarshalDesiredXRStatus = "cannot unmarshal desired composite resource status from RunFunctionResponse"
	errXRAsStruct               = "cannot encode composite resource to protocol buffer Struct well-known type"
	errStructFromUnstructured   = "cannot create Struct"
	errGetComposed              = "cannot get composed resource"
	errMarshalJSON              = "cannot marshal to JSON"

	errFmtApplyCD                     = "cannot apply composed resource %q"
	errFmtFetchCDConnectionDetails    = "cannot fetch connection details for composed resource %q (a %s named %s)"
	errFmtUnmarshalPipelineStepInput  = "cannot unmarshal input for Composition pipeline step %q"
	errFmtGetCredentialsFromSecret    = "cannot get Composition pipeline step %q credential %q from Secret"
	errFmtRunPipelineStep             = "cannot run Composition pipeline step %q"
	errFmtControllerMismatch          = "refusing to delete composed resource %q that is controlled by %s %q"
	errFmtCleanupLabelsCD             = "cannot cleanup composed resource labels of resource %q (a %s named %s)"
	errFmtDeleteCD                    = "cannot delete composed resource %q (a %s named %s)"
	errFmtUnmarshalDesiredCD          = "cannot unmarshal desired composed resource %q from RunFunctionResponse"
	errFmtRenderMetadata              = "cannot render metadata for composed resource %q"
	errFmtGenerateName                = "cannot generate a name for composed resource %q"
	errFmtCDAsStruct                  = "cannot encode composed resource %q to protocol buffer Struct well-known type"
	errFmtInvalidName                 = "cannot apply composed resource %q because it has an invalid name %q. Must be a valid RFC 1123 subdomain name."
	errFmtGetResourceMapping          = "cannot check if composed resource %q is namespaced (a %s named %s)"
	errFmtNamespacedXRClusterResource = "cannot apply cluster scoped composed resource %q (a %s named %s) for a namespaced composite resource."
	errFmtFetchBootstrapRequirements  = "cannot fetch bootstrap required resources for requirement %q"
	errFmtFetchBootstrapSchemas       = "cannot fetch bootstrap required schema for requirement %q"
	errFmtNamespaceOverridden         = "cannot create composed resource %q in namespace %q, using XR namespace %q instead"
)

// PipelineFatalErrorFmt is the format string used by PipelineFatalError.Error
// and is exported so callers (typically tests) can recognize the error string
// without depending on the typed value.
const PipelineFatalErrorFmt = "pipeline step %q returned a fatal result: %s"

// PipelineFatalError indicates that a function pipeline step returned a
// result with SEVERITY_FATAL. Callers can use errors.As to distinguish it
// from other reconcile errors and recover any side effects (events,
// conditions, recorded resource selectors) that the pipeline produced before
// failing. The same type is returned by the operation reconciler; render
// packages alias it for caller convenience.
type PipelineFatalError struct {
	Step    string
	Message string
}

// Error formats the error so that reconciler events and condition messages
// remain identical to the previous untyped error.
func (e *PipelineFatalError) Error() string {
	return fmt.Sprintf(PipelineFatalErrorFmt, e.Step, e.Message)
}

// Server-side-apply field owners. We need two of these because it's possible
// an invocation of this controller will operate on the same resource in two
// different contexts. For example if an XR composes another XR we'll spin up
// two XR controllers. The 'parent' XR controller will treat the child XR as a
// composed resource, while the child XR controller will treat it as an XR. The
// controller owns different parts of the resource (i.e. has different fully
// specified intent) depending on the context.
const (
	// FieldOwnerXR owns the fields this controller mutates on composite
	// resources (XR).
	FieldOwnerXR = "apiextensions.crossplane.io/composite"

	// FieldOwnerComposedPrefix owns the fields this controller mutates on composed
	// resources.
	FieldOwnerComposedPrefix = "apiextensions.crossplane.io/composed"
)

// A FunctionComposer supports composing resources using a pipeline of
// Composition Functions. It ignores the P&T resources array.
type FunctionComposer struct {
	client    client.Client
	composite xr
	pipeline  FunctionRunner
	resources xfn.RequiredResourcesFetcher
	schemas   xfn.RequiredSchemasFetcher
	tracker   dependency.Tracker

	// Whether function-controlled deletion is enabled.
	functionControlledDeletion bool
}

type xr struct {
	names.NameGenerator
	ConnectionDetailsFetcher
	ComposedResourceObserver
	ComposedResourceGarbageCollector
	ManagedFieldsUpgrader
}

// A FunctionRunner runs a single Composition Function.
type FunctionRunner interface {
	// RunFunction runs the named FunctionRevision of a Composition Function.
	RunFunction(ctx context.Context, rev string, req *fnv1.RunFunctionRequest) (*fnv1.RunFunctionResponse, error)
}

// A FunctionRunnerFn is a function that can run a Composition Function.
type FunctionRunnerFn func(ctx context.Context, rev string, req *fnv1.RunFunctionRequest) (*fnv1.RunFunctionResponse, error)

// RunFunction runs the named FunctionRevision of a Composition Function with
// the supplied request.
func (fn FunctionRunnerFn) RunFunction(ctx context.Context, rev string, req *fnv1.RunFunctionRequest) (*fnv1.RunFunctionResponse, error) {
	return fn(ctx, rev, req)
}

// A ConnectionSecretOwner is a resource with a connection secret.
type ConnectionSecretOwner interface {
	resource.Object
	resource.ConnectionSecretWriterTo
}

// A ConnectionDetailsFetcher fetches connection details for the supplied
// Connection Secret owner.
type ConnectionDetailsFetcher interface {
	FetchConnection(ctx context.Context, so ConnectionSecretOwner) (managed.ConnectionDetails, error)
}

// A ComposedResourceObserver observes existing composed resources.
type ComposedResourceObserver interface {
	ObserveComposedResources(ctx context.Context, xr resource.Composite) (ComposedResourceStates, error)
}

// A ComposedResourceObserverFn observes existing composed resources.
type ComposedResourceObserverFn func(ctx context.Context, xr resource.Composite) (ComposedResourceStates, error)

// ObserveComposedResources observes existing composed resources.
func (fn ComposedResourceObserverFn) ObserveComposedResources(ctx context.Context, xr resource.Composite) (ComposedResourceStates, error) {
	return fn(ctx, xr)
}

// A ComposedResourceGarbageCollector deletes observed composed resources that
// are no longer desired.
type ComposedResourceGarbageCollector interface {
	GarbageCollectComposedResources(ctx context.Context, owner metav1.Object, observed, desired ComposedResourceStates) error
}

// A ComposedResourceGarbageCollectorFn deletes observed composed resources that
// are no longer desired.
type ComposedResourceGarbageCollectorFn func(ctx context.Context, owner metav1.Object, observed, desired ComposedResourceStates) error

// GarbageCollectComposedResources deletes observed composed resources that are
// no longer desired.
func (fn ComposedResourceGarbageCollectorFn) GarbageCollectComposedResources(ctx context.Context, owner metav1.Object, observed, desired ComposedResourceStates) error {
	return fn(ctx, owner, observed, desired)
}

// A ManagedFieldsUpgrader upgrades an objects managed fields from client-side
// apply to server-side apply. This is necessary when an object was previously
// managed using client-side apply, but should now be managed using server-side
// apply. See https://github.com/kubernetes/kubernetes/issues/99003 for details.
type ManagedFieldsUpgrader = ssa.ManagedFieldsUpgrader

// A FunctionComposerOption is used to configure a FunctionComposer.
type FunctionComposerOption func(*FunctionComposer)

// WithCompositeConnectionDetailsFetcher configures how the FunctionComposer
// should get the composite resource's connection details.
func WithCompositeConnectionDetailsFetcher(f ConnectionDetailsFetcher) FunctionComposerOption {
	return func(p *FunctionComposer) {
		p.composite.ConnectionDetailsFetcher = f
	}
}

// WithComposedResourceObserver configures how the FunctionComposer should get existing
// composed resources.
func WithComposedResourceObserver(g ComposedResourceObserver) FunctionComposerOption {
	return func(p *FunctionComposer) {
		p.composite.ComposedResourceObserver = g
	}
}

// WithComposedResourceGarbageCollector configures how the FunctionComposer should
// garbage collect undesired composed resources.
func WithComposedResourceGarbageCollector(d ComposedResourceGarbageCollector) FunctionComposerOption {
	return func(p *FunctionComposer) {
		p.composite.ComposedResourceGarbageCollector = d
	}
}

// WithManagedFieldsUpgrader configures how the FunctionComposer should upgrade
// composed resources managed fields from client-side apply to
// server-side apply.
func WithManagedFieldsUpgrader(u ManagedFieldsUpgrader) FunctionComposerOption {
	return func(p *FunctionComposer) {
		p.composite.ManagedFieldsUpgrader = u
	}
}

// WithRequiredResourcesFetcher configures how the FunctionComposer should
// fetch required resources for composition functions.
func WithRequiredResourcesFetcher(f xfn.RequiredResourcesFetcher) FunctionComposerOption {
	return func(p *FunctionComposer) {
		p.resources = f
	}
}

// WithRequiredSchemasFetcher configures how the FunctionComposer should
// fetch required schemas for composition functions.
func WithRequiredSchemasFetcher(f xfn.RequiredSchemasFetcher) FunctionComposerOption {
	return func(p *FunctionComposer) {
		p.schemas = f
	}
}

// WithFunctionControlledDeletion enables Composition deletion policies. The
// composer then keeps referencing garbage collected composed resources until
// they're gone, so functions can see them being deleted.
func WithFunctionControlledDeletion(enabled bool) FunctionComposerOption {
	return func(p *FunctionComposer) {
		if !enabled {
			return
		}

		p.functionControlledDeletion = true
	}
}

// WithResourceTracker configures how the FunctionComposer records the resources
// an XR depends on - those it composes and those its functions require - so the
// XR controller can watch them, and so it can seed a function's request with the
// resources it required last reconcile.
func WithResourceTracker(t dependency.Tracker) FunctionComposerOption {
	return func(p *FunctionComposer) {
		p.tracker = t
	}
}

// NewFunctionComposer returns a new Composer that supports composing resources using
// both Patch and Transform (P&T) logic and a pipeline of Composition Functions.
func NewFunctionComposer(cached, uncached client.Client, r FunctionRunner, o ...FunctionComposerOption) *FunctionComposer {
	f := NewSecretConnectionDetailsFetcher(cached)

	c := &FunctionComposer{
		client: cached,

		composite: xr{
			ConnectionDetailsFetcher:         f,
			ComposedResourceObserver:         NewExistingComposedResourceObserver(cached, uncached, f),
			ComposedResourceGarbageCollector: NewDeletingComposedResourceGarbageCollector(cached),
			NameGenerator:                    names.NewNameGenerator(cached),
			ManagedFieldsUpgrader:            ssa.NewPatchingManagedFieldsUpgrader(cached, ssa.PrefixMatch(FieldOwnerComposedPrefix)),
		},

		pipeline:  r,
		resources: xfn.NewExistingRequiredResourcesFetcher(cached),
		schemas:   xfn.NopRequiredSchemasFetcher{},
		tracker:   dependency.NopTracker{},
	}

	for _, fn := range o {
		fn(c)
	}

	return c
}

// Compose resources using the Functions pipeline.
func (c *FunctionComposer) Compose(ctx context.Context, xr *composite.Unstructured, req CompositionRequest) (CompositionResult, error) { //nolint:gocognit // We probably don't want any further abstraction for the sake of reduced complexity.
	ctx = step.ForCompositions(ctx)
	tracer := otel.Tracer("crossplane")

	// Observe our existing composed resources. We need to do this before we
	// render any P&T templates, so that we can make sure we use the same
	// composed resource names (as in, metadata.name) every time. We know what
	// composed resources exist because we read them from our XR's
	// spec.resourceRefs, so it's crucial that we never create a composed
	// resource without first persisting a reference to it.
	observeCtx, observeSpan := tracer.Start(ctx, "composite.Observe")
	observed, err := c.composite.ObserveComposedResources(observeCtx, xr)
	if err != nil {
		finishSpan(observeSpan, err)
		return CompositionResult{}, errors.Wrap(err, errGetExistingCDs)
	}

	// Build the initial observed and desired state to be passed to our
	// Composition Function pipeline. The observed state includes the XR and its
	// current (persisted) connection details, as well as any existing composed
	// resource and their current connection details. The desired state includes
	// only the XR and its connection details, which will initially be identical
	// to the observed state.
	xrConns, err := c.composite.FetchConnection(observeCtx, xr)
	if err != nil {
		finishSpan(observeSpan, err)
		return CompositionResult{}, errors.Wrap(err, errFetchXRConnectionDetails)
	}

	o, err := AsState(xr, xrConns, observed)
	if err != nil {
		finishSpan(observeSpan, err)
		return CompositionResult{}, errors.Wrap(err, errBuildObserved)
	}
	observeSpan.End()

	// Time-to-live for this composition pipeline run. Each function returns
	// a TTL. The pipeline's TTL will be the shortest non-zero TTL returned
	// by any function. A TTL of zero means unlimited TTL.
	var ttl time.Duration

	// The Function pipeline starts with empty desired state.
	d := &fnv1.State{}

	events := []TargetedEvent{}
	conditions := []TargetedCondition{}

	// The resources this XR's functions require, accumulated across pipeline
	// steps. We record them - along with the resources the XR composes - so the
	// XR controller can watch them, and so we can seed them into the function's
	// request next reconcile.
	xrKey := client.ObjectKeyFromObject(xr)
	required := []dependency.Requirement{}

	// The Function context always starts empty.
	fctx := &structpb.Struct{Fields: map[string]*structpb.Value{}}

	// Get the composition name for tracing attributes.
	compositionName := ""
	if req.Revision != nil {
		compositionName = req.Revision.GetLabels()[v1.LabelCompositionName]
	}

	pipelineCtx, pipelineSpan := tracer.Start(ctx, "composite.RunFunctionPipeline")

	// Share the active OpenTelemetry trace ID so steps correlate with traces.
	var traceID string
	if sc := trace.SpanContextFromContext(pipelineCtx); sc.HasTraceID() {
		traceID = sc.TraceID().String()
	} else {
		traceID = uuid.NewString()
	}

	// Run any Composition Functions in the pipeline. Each Function may mutate
	// the desired state returned by the last, and each Function may produce
	// results that will be emitted as events.
	for stepIndex, fn := range req.Revision.Spec.Pipeline {
		stepSpanCtx, stepSpan := tracer.Start(pipelineCtx, "composite.PipelineStep")
		if stepSpan.IsRecording() {
			stepSpan.SetAttributes(attribute.String("step.name", fn.Step))
		}

		fnreq := &fnv1.RunFunctionRequest{Observed: o, Desired: d, Context: fctx}

		if fn.Input != nil {
			in := &structpb.Struct{}
			if err := in.UnmarshalJSON(fn.Input.Raw); err != nil {
				wrappedErr := errors.Wrapf(err, errFmtUnmarshalPipelineStepInput, fn.Step)
				finishSpan(stepSpan, wrappedErr)
				finishSpan(pipelineSpan, wrappedErr)
				return CompositionResult{}, wrappedErr
			}

			fnreq.Input = in
		}

		fnreq.Credentials = map[string]*fnv1.Credentials{}
		for _, cs := range fn.Credentials {
			// For now, we only support loading credentials from secrets.
			if cs.Source != v1.FunctionCredentialsSourceSecret || cs.SecretRef == nil {
				continue
			}

			s := &corev1.Secret{}
			if err := c.client.Get(stepSpanCtx, client.ObjectKey{Namespace: cs.SecretRef.Namespace, Name: cs.SecretRef.Name}, s); err != nil {
				// If the secret is not found and the credential is optional,
				// skip it and continue with the pipeline. Record an event to
				// inform users the optional credential was not found.
				if kerrors.IsNotFound(err) && ptr.Deref(cs.ResolvePolicy, v1.CredentialResolvePolicyRequired) == v1.CredentialResolvePolicyOptional {
					events = append(events, TargetedEvent{
						Event: event.Normal(reasonCompose, fmt.Sprintf("Optional credential %q not found (secret %s/%s does not exist), continuing without it",
							cs.Name, cs.SecretRef.Namespace, cs.SecretRef.Name)),
						Detail: fmt.Sprintf("Pipeline step %q", fn.Step),
						Target: CompositionTargetComposite,
					})
					continue
				}
				// For required credentials or non-NotFound errors (e.g., permission errors),
				// always return the error.
				wrappedErr := errors.Wrapf(err, errFmtGetCredentialsFromSecret, fn.Step, cs.Name)
				finishSpan(stepSpan, wrappedErr)
				finishSpan(pipelineSpan, wrappedErr)
				return CompositionResult{}, wrappedErr
			}

			fnreq.Credentials[cs.Name] = &fnv1.Credentials{
				Source: &fnv1.Credentials_CredentialData{
					CredentialData: &fnv1.CredentialData{
						Data: s.Data,
					},
				},
			}
		}

		// Pre-populate the requirements we already know this step needs, so the
		// function can resolve in a single call and the request's cache tag
		// reflects their current content. They come from two places: bootstrap
		// requirements declared on the Composition, and the requirements this
		// step returned last reconcile (remembered by the tracker). Bootstrap
		// requirements are authoritative, so we fetch them first.
		fnreq.RequiredResources = map[string]*fnv1.Resources{}
		fnreq.RequiredSchemas = map[string]*fnv1.Schema{}

		if fn.Requirements != nil {
			for _, sel := range fn.Requirements.RequiredResources {
				psel := xfn.ToProtobufResourceSelector(&sel)
				resources, err := c.resources.Fetch(stepSpanCtx, psel)
				if err != nil {
					wrappedErr := errors.Wrapf(err, errFmtFetchBootstrapRequirements, sel.RequirementName)
					finishSpan(stepSpan, wrappedErr)
					finishSpan(pipelineSpan, wrappedErr)
					return CompositionResult{}, wrappedErr
				}
				fnreq.RequiredResources[sel.RequirementName] = resources

				// Track bootstrap requirements so we watch them, even if the
				// function doesn't re-declare them in its response.
				required = append(required, dependency.Requirement{Step: fn.Step, Name: sel.RequirementName, Reference: ReferenceFromSelector(psel)})
			}

			for _, sel := range fn.Requirements.RequiredSchemas {
				schema, err := c.schemas.Fetch(stepSpanCtx, xfn.ToProtobufSchemaSelector(&sel))
				if err != nil {
					wrappedErr := errors.Wrapf(err, errFmtFetchBootstrapSchemas, sel.RequirementName)
					finishSpan(stepSpan, wrappedErr)
					finishSpan(pipelineSpan, wrappedErr)
					return CompositionResult{}, wrappedErr
				}
				fnreq.RequiredSchemas[sel.RequirementName] = schema
			}
		}

		// Seed the resources this step required last reconcile, under the same
		// requirement names, so the function sees them on its first call and its
		// cache tag reflects their current content. We skip names bootstrap
		// already filled (they're authoritative), and treat this as best-effort:
		// a fetch failure just means the function resolves that resource itself.
		for _, r := range c.tracker.Requirements(xrKey, fn.Step) {
			if _, exists := fnreq.GetRequiredResources()[r.Name]; exists {
				continue
			}
			res, err := c.resources.Fetch(stepSpanCtx, SelectorFromReference(r.Reference))
			if err != nil {
				continue
			}
			fnreq.RequiredResources[r.Name] = res
		}

		// NOTE(negz): We seed required resources, but not required
		// schemas. A function's dynamically required schemas are
		// resolved after this tag is computed, so a change to one won't
		// invalidate a cached response until its TTL expires. Bootstrap
		// schemas (fetched above) are in the tag. Schemas change rarely
		// and aren't watched, so we accept this.
		fnreq.Meta = &fnv1.RequestMeta{Tag: Tag(fnreq), Capabilities: xfn.SupportedCapabilities()}

		// Add step metadata to context for use by downstream components like InspectedRunner.
		stepCtx := step.ContextWithStepMetaForCompositions(stepSpanCtx, traceID, fn.Step, int32(stepIndex), compositionName)

		// Resolve the FunctionRevision to run for this step. A step that
		// references a function by OCI reference runs the revision the
		// CompositionRevision controller created for it. A step that
		// references an installed Function by name runs that Function's
		// active revision.
		rev, err := FunctionRevisionForStep(stepSpanCtx, c.client, fn)
		if err != nil {
			wrappedErr := errors.Wrapf(err, errFmtRunPipelineStep, fn.Step)
			finishSpan(stepSpan, wrappedErr)
			finishSpan(pipelineSpan, wrappedErr)
			return CompositionResult{}, wrappedErr
		}
		if stepSpan.IsRecording() {
			stepSpan.SetAttributes(attribute.String("function.revision", rev))
		}

		rsp, err := c.pipeline.RunFunction(stepCtx, rev, fnreq)
		if err != nil {
			wrappedErr := errors.Wrapf(err, errFmtRunPipelineStep, fn.Step)
			finishSpan(stepSpan, wrappedErr)
			finishSpan(pipelineSpan, wrappedErr)
			return CompositionResult{}, wrappedErr
		}

		// Record what this step required so we can watch it, and seed it next
		// reconcile. The response carries the step's requirements whether it ran
		// or was served from cache. We track both the current and deprecated
		// fields, since the fetching runner resolves both.
		for name, sel := range rsp.GetRequirements().GetResources() {
			required = append(required, dependency.Requirement{Step: fn.Step, Name: name, Reference: ReferenceFromSelector(sel)})
		}
		for name, sel := range rsp.GetRequirements().GetExtraResources() { //nolint:staticcheck // We still resolve the deprecated field, so we must track it too.
			required = append(required, dependency.Requirement{Step: fn.Step, Name: name, Reference: ReferenceFromSelector(sel)})
		}

		// If this Function specified a non-zero TTL that's less than
		// the current recorded TTL for the pipeline, it's the new TTL
		// for the pipeline.
		if d := rsp.GetMeta().GetTtl().AsDuration(); d > 0 && (ttl == 0 || d < ttl) {
			ttl = d
		}

		// Pass the desired state returned by this Function to the next one.
		d = rsp.GetDesired()

		// Pass the Function context returned by this Function to the next one.
		// We intentionally discard/ignore this after the last Function runs.
		fctx = rsp.GetContext()

		for _, c := range rsp.GetConditions() {
			var status corev1.ConditionStatus

			switch c.GetStatus() {
			case fnv1.Status_STATUS_CONDITION_TRUE:
				status = corev1.ConditionTrue
			case fnv1.Status_STATUS_CONDITION_FALSE:
				status = corev1.ConditionFalse
			case fnv1.Status_STATUS_CONDITION_UNKNOWN, fnv1.Status_STATUS_CONDITION_UNSPECIFIED:
				status = corev1.ConditionUnknown
			}

			conditions = append(conditions, TargetedCondition{
				Condition: xpv2.Condition{
					Type:               xpv2.ConditionType(c.GetType()),
					Status:             status,
					LastTransitionTime: metav1.Now(),
					Reason:             xpv2.ConditionReason(c.GetReason()),
					Message:            c.GetMessage(),
				},
				Target: convertTarget(c.GetTarget()),
			})
		}

		// Results of fatal severity stop the Composition process. Other results
		// are accumulated to be emitted as events by the Reconciler.
		for _, rs := range rsp.GetResults() {
			reason := event.Reason(rs.GetReason())
			if reason == "" {
				reason = reasonCompose
			}

			e := TargetedEvent{Target: convertTarget(rs.GetTarget())}

			switch rs.GetSeverity() {
			case fnv1.Severity_SEVERITY_FATAL:
				fatalErr := &PipelineFatalError{Step: fn.Step, Message: rs.GetMessage()}
				finishSpan(stepSpan, fatalErr)
				finishSpan(pipelineSpan, fatalErr)
				return CompositionResult{Events: events, Conditions: conditions}, fatalErr
			case fnv1.Severity_SEVERITY_WARNING:
				e.Event = event.Warning(reason, errors.New(rs.GetMessage()))
				e.Detail = fmt.Sprintf("Pipeline step %q", fn.Step)
			case fnv1.Severity_SEVERITY_NORMAL:
				e.Event = event.Normal(reason, rs.GetMessage())
				e.Detail = fmt.Sprintf("Pipeline step %q", fn.Step)
			case fnv1.Severity_SEVERITY_UNSPECIFIED:
				// We could hit this case if a Function was built against a newer
				// protobuf than this build of Crossplane, and the new protobuf
				// introduced a severity that we don't know about.
				e.Event = event.Warning(reason, errors.Errorf("Pipeline step %q returned a result of unknown severity (assuming warning): %s", fn.Step, rs.GetMessage()))
				// Explicitly target only the XR, since we're including information
				// about an exceptional, unexpected state.
				e.Target = CompositionTargetComposite
			}

			events = append(events, e)
		}

		stepSpan.End()
	}
	pipelineSpan.End()

	// Load and apply our desired composed resources from the Function pipeline.
	applyCtx, applySpan := tracer.Start(ctx, "composite.ApplyComposedResources")
	desired := ComposedResourceStates{}

	for name, dr := range d.GetResources() {
		cd := composed.New()
		if err := xfn.FromStruct(cd, dr.GetResource()); err != nil {
			wrappedErr := errors.Wrapf(err, errFmtUnmarshalDesiredCD, name)
			finishSpan(applySpan, wrappedErr)
			return CompositionResult{}, wrappedErr
		}

		// If this desired resource state pertains to an existing composed
		// resource we want to maintain its name and namespace.
		or, ok := observed[ResourceName(name)]
		if ok {
			cd.SetNamespace(or.Resource.GetNamespace())
			cd.SetName(or.Resource.GetName())
			cd.SetGenerateName(or.Resource.GetGenerateName())
		}

		// If the XR is namespaced then the composed resource must be too.
		// Check every resource, even if it has a namespace set, because
		// functions can set one on cluster scoped resources.
		if xr.GetNamespace() != "" {
			isNs, err := c.client.IsObjectNamespaced(cd)
			if err != nil {
				wrappedErr := errors.Wrapf(err, errFmtGetResourceMapping, name, cd.GetKind(), cd.GetName())
				finishSpan(applySpan, wrappedErr)
				return CompositionResult{}, wrappedErr
			}

			if !isNs {
				nsErr := errors.Errorf(errFmtNamespacedXRClusterResource, name, cd.GetKind(), cd.GetName())
				finishSpan(applySpan, nsErr)
				return CompositionResult{}, nsErr
			}
		}

		// Emit a warning if the XR is namespaced and the composed resource has
		// a different namespace. The namespace will be overwritten to match the
		// XR's namespace.
		if xr.GetNamespace() != "" && cd.GetNamespace() != "" && cd.GetNamespace() != xr.GetNamespace() {
			events = append(events, TargetedEvent{
				Event:  event.Warning(reasonNamespaceOverridden, errors.Errorf(errFmtNamespaceOverridden, name, cd.GetNamespace(), xr.GetNamespace())),
				Target: CompositionTargetComposite,
			})
		}

		// Set standard composed resource metadata that is derived from the XR.
		if err := RenderComposedResourceMetadata(cd, xr, ResourceName(name)); err != nil {
			wrappedErr := errors.Wrapf(err, errFmtRenderMetadata, name)
			finishSpan(applySpan, wrappedErr)
			return CompositionResult{}, wrappedErr
		}

		// Generate a name. We want to allocate this name before we actually
		// create the resource so that we can persist a resourceRef to it.
		// This ensures we don't leak composed resources - see
		// UpdateResourceRefs below.
		// Note: there is no guarantee this names stays free. But the chance
		// that it's taken before we create the object is low (there are 8
		// million names).
		if cd.GetName() == "" {
			if err := c.composite.GenerateName(applyCtx, cd); err != nil {
				cdErr := ComposedResourceError{
					Message:  fmt.Sprintf(errFmtGenerateName, name),
					Composed: cd,
					Err:      err,
				}
				finishSpan(applySpan, cdErr)
				return CompositionResult{}, cdErr
			}
		}

		// Validate name.
		if ok, _ := names.ValidateName(cd.GetName(), cd.GetObjectKind().GroupVersionKind().GroupKind()); !ok {
			nameErr := errors.Errorf(errFmtInvalidName, name, cd.GetName())
			finishSpan(applySpan, nameErr)
			return CompositionResult{}, nameErr
		}

		// TODO(negz): Should we try to automatically derive readiness if the
		// Function returns READY_UNSPECIFIED? Is it safe to assume that if the
		// Function doesn't have an opinion about readiness then we should look
		// for the Ready: True status condition?
		desired[ResourceName(name)] = ComposedResourceState{
			Resource:          cd,
			ConnectionDetails: dr.GetConnectionDetails(),
			Ready:             dr.GetReady() == fnv1.Ready_READY_TRUE,
		}
	}

	// Deleting an XR with orphan propagation strips our owner reference from its
	// composed resources.
	if meta.WasDeleted(xr) {
		if len(observed) > 0 && len(owned(xr, observed)) == 0 {
			// Kubernetes may have finished orphaning them before we
			// reconciled, leaving no other sign of it. The XR still references
			// composed resources but owns none of them, so assume it was
			// orphaned: desire nothing, so it finishes deleting without
			// composing anything new.
			desired = ComposedResourceStates{}
		} else {
			// Don't take back composed resources that lost our controller
			// reference.
			for name, cd := range observed {
				if _, ok := desired[name]; ok && metav1.GetControllerOf(cd.Resource) == nil {
					delete(desired, name)
				}
			}
		}
	}

	// Garbage collect any observed resources that aren't part of our final
	// desired state. We must do this before we update the XR's resource
	// references to ensure that we don't forget and leak them if a delete
	// fails.
	if err := c.composite.GarbageCollectComposedResources(applyCtx, xr, observed, desired); err != nil {
		wrappedErr := errors.Wrap(err, errGarbageCollectCDs)
		finishSpan(applySpan, wrappedErr)
		return CompositionResult{}, wrappedErr
	}

	// Record references to all desired composed resources. We need to do this
	// before we apply the composed resources in order to avoid potentially
	// leaking them. For example if we create three composed resources with
	// randomly generated names and hit an error applying the second one we need
	// to know that the first one (that _was_ created) exists next time we
	// reconcile the XR.
	known := referenced(xr, desired, observed, c.functionControlledDeletion)

	refs := composite.New(composite.WithSchema(xr.Schema), composite.WithGroupVersionKind(xr.GroupVersionKind()))
	refs.SetNamespace(xr.GetNamespace())
	refs.SetName(xr.GetName())
	UpdateResourceRefs(refs, known)

	// Persist our updated composed resource references. We want this to be an
	// atomic replace of the entire array. Note that we're relying on the status
	// patch that immediately follows to load the latest version of uxr from the
	// API server.
	//nolint:staticcheck // TODO(adamwg) Stop using client.Apply after the v2.2 release.
	if err := c.client.Patch(applyCtx, refs, client.Apply, client.ForceOwnership, client.FieldOwner(FieldOwnerXR)); err != nil {
		// It's important we don't proceed if this fails, because we need to be
		// sure we've persisted our resource references before we create any new
		// composed resources below.
		wrappedErr := errors.Wrap(err, errApplyXRRefs)
		finishSpan(applySpan, wrappedErr)
		return CompositionResult{}, wrappedErr
	}

	// TODO: Remove this call to Upgrade once no supported version of Crossplane
	// have native P&T available. We only need to upgrade field managers if the
	// native PTComposer might have applied the composed resources before, using
	// the default client-side apply field manager "crossplane", but now
	// migrated to use Composition functions, which uses server-side apply
	// instead. Without this managedFields upgrade, the composed resources ends
	// up having shared ownership of fields and field removals won't sync
	// properly.
	for _, cd := range observed {
		if err := c.composite.Upgrade(applyCtx, cd.Resource); err != nil {
			wrappedErr := errors.Wrap(err, "cannot upgrade composed resource's managed fields from client-side to server-side apply")
			finishSpan(applySpan, wrappedErr)
			return CompositionResult{}, wrappedErr
		}
	}

	// Produce our array of resources to return to the Reconciler. The
	// Reconciler uses this array to determine whether the XR is ready.
	resources := make([]ComposedResource, 0, len(desired))

	// We apply all of our desired resources before we observe them in the loop
	// below. This ensures that issues observing and processing one composed
	// resource won't block the application of another.
	for name, cd := range desired {
		// We don't need any crossplane-runtime resource.Applicator style apply
		// options here because server-side apply takes care of everything.
		// Specifically it will merge rather than replace owner references (e.g.
		// for Usages), and will fail if we try to add a controller reference to
		// a resource that already has a different one.
		// NOTE(phisco): We need to set a field owner unique for each XR here,
		// this prevents multiple XRs composing the same resource to be
		// continuously alternated as controllers.
		//nolint:staticcheck // TODO(adamwg) Stop using client.Apply after the v2.2 release.
		if err := c.client.Patch(applyCtx, cd.Resource, client.Apply, client.ForceOwnership, client.FieldOwner(ComposedFieldOwnerName(xr))); err != nil {
			if kerrors.IsInvalid(err) {
				// We tried applying an invalid resource, we can't tell whether
				// this means the resource will never be valid or it will if we
				// run again the composition after some other resource is
				// created or updated successfully. So, we emit a warning event
				// and move on.
				// We mark the resource as not synced, so that once we get to
				// decide the XR's Synced condition, we can set it to false if
				// any of the resources didn't sync successfully.
				applySpan.RecordError(err)
				applySpan.SetStatus(codes.Error, err.Error())
				events = append(events, TargetedEvent{
					Event:  event.Warning(reasonCompose, errors.Wrapf(err, errFmtApplyCD, name)),
					Target: CompositionTargetComposite,
				})
				// NOTE(phisco): here we behave differently w.r.t. the native
				// p&t composer, as we respect the readiness reported by
				// functions, while there we defaulted to also set ready false
				// in case of apply errors.
				resources = append(resources, ComposedResource{ResourceName: name, Ready: cd.Ready, Synced: false})

				continue
			}

			cdErr := ComposedResourceError{
				Message:  fmt.Sprintf(errFmtApplyCD, name),
				Composed: cd.Resource,
				Err:      err,
			}
			finishSpan(applySpan, cdErr)
			return CompositionResult{}, cdErr
		}
		resources = append(resources, ComposedResource{ResourceName: name, Ready: cd.Ready, Synced: true})
	}
	applySpan.End()

	// Our goal here is to patch our XR's status using server-side apply. We
	// want the resulting, patched object loaded into uxr. We need to pass in
	// only our "fully specified intent" - i.e. only the fields that we actually
	// care about. FromStruct will replace uxr's backing map[string]any with the
	// content of GetResource (i.e. the desired status). We then need to set its
	// GVK and name so that our client knows what resource to patch.
	statusCtx, statusSpan := tracer.Start(ctx, "composite.UpdateStatus")
	v := xr.GetAPIVersion()
	k := xr.GetKind()
	ns := xr.GetNamespace()
	n := xr.GetName()
	u := xr.GetUID()
	cs := xr.GetConditions()
	dp := xr.GetDeletionPolicy()

	if err := xfn.FromStruct(xr, d.GetComposite().GetResource()); err != nil {
		wrappedErr := errors.Wrap(err, errUnmarshalDesiredXRStatus)
		finishSpan(statusSpan, wrappedErr)
		return CompositionResult{}, wrappedErr
	}

	xr.SetAPIVersion(v)
	xr.SetKind(k)
	xr.SetNamespace(ns)
	xr.SetName(n)
	xr.SetUID(u)

	// Include any pending conditions so we don't lose them. SetConditions
	// will set conditions to nil if it's not passed any arguments. SSA
	// interprets this as null and rejects it, so we only set them if
	// there's actually some to set.
	if len(cs) > 0 {
		xr.SetConditions(cs...)
	}

	// Keep the recorded deletion policy. The pipeline can't change it, and
	// leaving it out of this apply would delete it.
	xr.SetDeletionPolicy(dp)

	// NOTE(phisco): Here we are fine using a hardcoded field owner as there is
	// no risk of conflict between different XRs.
	//nolint:staticcheck // TODO(adamwg) Stop using client.Apply after the v2.2 release.
	if err := c.client.Status().Patch(statusCtx, xr, client.Apply, client.ForceOwnership, client.FieldOwner(FieldOwnerXR)); err != nil {
		// Note(phisco): here we are fine with this error being terminal, as
		// there is no other resource to apply that might eventually resolve
		// this issue.
		wrappedErr := errors.Wrap(err, errApplyXRStatus)
		finishSpan(statusSpan, wrappedErr)
		return CompositionResult{}, wrappedErr
	}
	statusSpan.End()

	var ready *bool

	switch d.GetComposite().GetReady() {
	case fnv1.Ready_READY_TRUE:
		ready = new(true)
	case fnv1.Ready_READY_FALSE:
		ready = new(false)
	case fnv1.Ready_READY_UNSPECIFIED:
		// Remains nil.
	}

	// Record the resources this XR depends on so the controller can watch them.
	// A resource it composes is matched by name; a resource it requires is
	// matched by name or label.
	composed := make([]dependency.Reference, 0, len(known))
	for _, cd := range known {
		composed = append(composed, dependency.Reference{
			GVK:       cd.Resource.GetObjectKind().GroupVersionKind(),
			Namespace: cd.Resource.GetNamespace(),
			Name:      cd.Resource.GetName(),
		})
	}
	c.tracker.Track(xrKey, composed, required)

	return CompositionResult{
		Composed:          resources,
		ConnectionDetails: d.GetComposite().GetConnectionDetails(),
		Ready:             ready,
		Events:            events,
		Conditions:        conditions,
		TTL:               ttl,
		Existing:          len(controlled(xr, observed)),
	}, nil
}

// referenced returns the composed resources the XR should reference: everything
// the pipeline desires, plus - when retain is true - every composed resource the
// XR controls that still exists, so functions can see it being deleted.
func referenced(xr metav1.Object, desired, observed ComposedResourceStates, retain bool) ComposedResourceStates {
	if !retain {
		return desired
	}

	known := make(ComposedResourceStates, len(desired)+len(observed))
	maps.Copy(known, controlled(xr, observed))
	maps.Copy(known, desired)

	return known
}

// Tag uniquely identifies a request. Two identical requests created by the
// same Crossplane binary will produce identical tags. Different builds of
// Crossplane may produce different tags for the same inputs. See the docs for
// the Deterministic protobuf MarshalOption for more details.
func Tag(req *fnv1.RunFunctionRequest) string {
	m := proto.MarshalOptions{Deterministic: true}

	b, err := m.Marshal(req)
	if err != nil {
		return ""
	}

	h := sha256.Sum256(b)

	return hex.EncodeToString(h[:])
}

// ComposedFieldOwnerName generates a unique field owner name
// for a given Crossplane composite resource (XR). This uniqueness is crucial to
// prevent multiple XRs, which compose the same resource, from continuously
// alternating as controllers.
//
// The function generates a deterministic hash based on the XR's name and
// GroupKind (GK), ensuring consistency even during system restores. The hash
// does not include the XR's UID (as it's not deterministic), namespace (XRs
// don't have one), or version (to allow version changes without needing to
// update the field owner name).
//
// We decided to include the GK in the hash to prevent transferring ownership of
// composed resources across XRs with whole new GK, as that should not be
// supported without manual intervention.
//
// Given that field owner names are limited to 128 characters, the function
// truncates the hash to 32 characters. A longer hash was deemed unnecessary.
func ComposedFieldOwnerName(xr *composite.Unstructured) string {
	h := sha256.New()
	_, _ = h.Write([]byte(xr.GetName() + xr.GroupVersionKind().GroupKind().String()))

	return fmt.Sprintf("%s/%x", FieldOwnerComposedPrefix, h.Sum(nil))
}

// An ExistingComposedResourceObserver uses an XR's resource references to load
// any existing composed resources from the API server. It also loads their
// connection details.
type ExistingComposedResourceObserver struct {
	cached   client.Reader
	uncached client.Reader
	details  ConnectionDetailsFetcher
}

// NewExistingComposedResourceObserver returns a ComposedResourceGetter that
// fetches an XR's existing composed resources.
func NewExistingComposedResourceObserver(c, uc client.Reader, f ConnectionDetailsFetcher) *ExistingComposedResourceObserver {
	return &ExistingComposedResourceObserver{cached: c, uncached: uc, details: f}
}

// ObserveComposedResources begins building composed resource state by
// fetching any existing composed resources referenced by the supplied composite
// resource, as well as their connection details.
func (g *ExistingComposedResourceObserver) ObserveComposedResources(ctx context.Context, xr resource.Composite) (ComposedResourceStates, error) {
	ors := ComposedResourceStates{}

	for _, ref := range xr.GetResourceReferences() {
		// The PTComposer writes references to resources that it didn't actually
		// render or create. It has to create these placeholder refs because it
		// supports anonymous (unnamed) resource templates; it needs to be able
		// associate entries a Composition's spec.resources array with entries
		// in an XR's spec.resourceRefs array by their index. These references
		// won't have a name - we won't be able to get them because they don't
		// reference a resource that actually exists. We make this check to
		// cover the (hopefully tiny) edge case where an XR has switched from
		// P&T Composition to Functions, but has one or more composed resources
		// that have been failing to render.
		if ref.Name == "" {
			continue
		}

		// Cluster scoped XRs can compose resources either at the cluster scope,
		// or in arbitrary namespaces. They can optionally include a namespace
		// in their composed resource references. Namespaced XRs must compose
		// resources in their own namespace.
		nn := types.NamespacedName{Namespace: ref.Namespace, Name: ref.Name}
		if xr.GetNamespace() != "" {
			nn.Namespace = xr.GetNamespace()
		}

		r := composed.New(composed.FromReference(ref))

		err := g.cached.Get(ctx, nn, r)
		if kerrors.IsNotFound(err) {
			// We believe we created this resource, but it is not in the cache yet?  Try again without the cache.
			err = g.uncached.Get(ctx, nn, r)
			if kerrors.IsNotFound(err) {
				// We believe we created this resource, but it no longer exists.
				continue
			}
		}

		if err != nil {
			return nil, errors.Wrap(err, errGetComposed)
		}

		if c := metav1.GetControllerOf(r); c != nil && c.UID != xr.GetUID() {
			// If we don't control this resource we just pretend it doesn't
			// exist. We might try to render and re-create it later, but that
			// should fail because we check the controller ref there too.
			continue
		}

		name := ResourceName(xcrd.GetCompositionResourceName(r))
		if name == "" {
			return nil, errors.New(errAnonymousCD)
		}

		conn, err := g.details.FetchConnection(ctx, r)
		if err != nil {
			return nil, errors.Wrapf(err, errFmtFetchCDConnectionDetails, name, r.GetKind(), r.GetName())
		}

		ors[name] = ComposedResourceState{Resource: r, ConnectionDetails: conn}
	}

	return ors, nil
}

// AsState builds state for a RunFunctionRequest from the XR and composed
// resources.
func AsState(xr resource.Composite, xc managed.ConnectionDetails, rs ComposedResourceStates) (*fnv1.State, error) {
	r, err := xfn.AsStruct(xr)
	if err != nil {
		return nil, errors.Wrap(err, errXRAsStruct)
	}

	oxr := &fnv1.Resource{Resource: r, ConnectionDetails: xc}

	ocds := make(map[string]*fnv1.Resource)
	for name, or := range rs {
		r, err := xfn.AsStruct(or.Resource)
		if err != nil {
			return nil, errors.Wrapf(err, errFmtCDAsStruct, name)
		}

		ocds[string(name)] = &fnv1.Resource{Resource: r, ConnectionDetails: or.ConnectionDetails}
	}

	return &fnv1.State{Composite: oxr, Resources: ocds}, nil
}

// An DeletingComposedResourceGarbageCollector deletes undesired composed resources from
// the API server.
type DeletingComposedResourceGarbageCollector struct {
	client                     client.Writer
	functionControlledDeletion bool
}

// NewDeletingComposedResourceGarbageCollector returns a ComposedResourceDeleter that
// deletes undesired composed resources from the API server.
func NewDeletingComposedResourceGarbageCollector(c client.Writer, o ...DeletingComposedResourceGarbageCollectorOption) *DeletingComposedResourceGarbageCollector {
	d := &DeletingComposedResourceGarbageCollector{client: c}
	for _, fn := range o {
		fn(d)
	}

	return d
}

// A DeletingComposedResourceGarbageCollectorOption configures a
// DeletingComposedResourceGarbageCollector.
type DeletingComposedResourceGarbageCollectorOption func(d *DeletingComposedResourceGarbageCollector)

// WithDeletionPolicies tells the garbage collector whether Composition deletion
// policies are enabled.
func WithDeletionPolicies(enabled bool) DeletingComposedResourceGarbageCollectorOption {
	return func(d *DeletingComposedResourceGarbageCollector) {
		d.functionControlledDeletion = enabled
	}
}

// deletionPolicy returns the deletion policy the XR recorded, or Background if
// it recorded none.
func deletionPolicy(xr *composite.Unstructured) v1.CompositionDeletionPolicy {
	if p := xr.GetDeletionPolicy(); p != "" {
		return p
	}

	return v1.CompositionDeletionPolicyBackground
}

// deletionPolicyOf returns the deletion policy a composed XR recorded. It
// returns an empty policy if the composed resource isn't an XR, or recorded none.
func deletionPolicyOf(cd resource.Composed) v1.CompositionDeletionPolicy {
	u, ok := cd.(*composed.Unstructured)
	if !ok {
		return ""
	}

	return (&composite.Unstructured{Unstructured: u.Unstructured}).GetDeletionPolicy()
}

// owned returns the observed composed resources with an owner reference to the
// supplied XR.
func owned(xr metav1.Object, observed ComposedResourceStates) ComposedResourceStates {
	out := make(ComposedResourceStates, len(observed))

	for name, cd := range observed {
		for _, ref := range cd.Resource.GetOwnerReferences() {
			if ref.UID == xr.GetUID() {
				out[name] = cd
				break
			}
		}
	}

	return out
}

// controlled returns the observed composed resources the supplied XR
// controls. The XR never deletes the others, so it shouldn't wait for them.
func controlled(xr metav1.Object, observed ComposedResourceStates) ComposedResourceStates {
	out := make(ComposedResourceStates, len(observed))

	for name, cd := range observed {
		if !metav1.IsControlledBy(cd.Resource, xr) {
			continue
		}

		out[name] = cd
	}

	return out
}

// GarbageCollectComposedResources deletes any composed resource that didn't
// come out the other end of the Composition Function pipeline (i.e. that wasn't
// in the final desired state after running the pipeline) from the API server.
func (d *DeletingComposedResourceGarbageCollector) GarbageCollectComposedResources(ctx context.Context, owner metav1.Object, observed, desired ComposedResourceStates) error {
	del := ComposedResourceStates{}

	for name, cd := range observed {
		if _, ok := desired[name]; !ok {
			del[name] = cd
		}
	}

	for name, cd := range del {
		// It's already being deleted. Deleting it again, or removing its
		// labels, would only repeat work, and we keep referencing it until
		// it's gone.
		if d.functionControlledDeletion && cd.Resource.GetDeletionTimestamp() != nil {
			continue
		}

		// Only garbage collect composed resources that we actually control.
		//
		// We set ourselves as the controller reference of every resource we
		// compose, so a resource whose controller reference isn't ours is not
		// ours to delete - even though it appears in observed because it's
		// referenced by the XR's spec.resourceRefs. Deleting a resource we don't
		// control would let anyone able to edit spec.resourceRefs use us as a
		// confused deputy to delete arbitrary resources (see
		// GHSA-77cv-mrm6-fr3c).
		switch c := metav1.GetControllerOf(cd.Resource); {
		case c == nil:
			// No controller reference: we can't prove we composed this resource,
			// so we never delete it. A resource we did compose can transiently
			// lose its controller reference - e.g. a backup/restore that doesn't
			// preserve owner UIDs - and will be re-adopted and collected on a
			// later reconcile once the reference is restored.
			continue
		case c.UID != owner.GetUID():
			return errors.Errorf(errFmtControllerMismatch, name, c.Kind, c.Name)
		}

		// Remove the labels that indicate this resource was owned by a
		// Composition. This helps differentiate whether a resource was deleted
		// due to garbage collection or because its owning composite was deleted.
		meta.RemoveLabels(cd.Resource, xcrd.LabelKeyNamePrefixForComposed, xcrd.LabelKeyClaimName, xcrd.LabelKeyClaimNamespace)

		if err := d.client.Update(ctx, cd.Resource); resource.IgnoreNotFound(err) != nil {
			return errors.Wrapf(err, errFmtCleanupLabelsCD, name, cd.Resource.GetObjectKind().GroupVersionKind().Kind, cd.Resource.GetName())
		}
		// Use foreground deletion, so nested XRs are deleted "bottom up". An XR
		// that deletes its own composed resources (e.g. Foreground or Pipeline
		// policy) gets background deletion instead, so Kubernetes garbage
		// collection leaves them alone and lets the XR handle their deletion
		// itself.
		policy := metav1.DeletePropagationForeground
		if d.functionControlledDeletion {
			switch deletionPolicyOf(cd.Resource) {
			case v1.CompositionDeletionPolicyForeground, v1.CompositionDeletionPolicyPipeline:
				policy = metav1.DeletePropagationBackground
			case v1.CompositionDeletionPolicyBackground:
			}
		}

		do := &client.DeleteOptions{}
		client.PropagationPolicy(policy).ApplyToDelete(do)

		if uid := cd.Resource.GetUID(); uid != "" {
			do.Preconditions = &metav1.Preconditions{UID: &uid}
		}
		// Delete the composed resource.
		if err := d.client.Delete(ctx, cd.Resource, do); resource.IgnoreNotFound(err) != nil {
			return errors.Wrapf(err, errFmtDeleteCD, name, cd.Resource.GetObjectKind().GroupVersionKind().Kind, cd.Resource.GetName())
		}
	}

	return nil
}

// UpdateResourceRefs updates the supplied state to ensure the XR references all
// composed resources that exist or are pending creation.
func UpdateResourceRefs(xr resource.Composite, desired ComposedResourceStates) {
	namespaced := xr.GetNamespace() != ""

	refs := make([]corev1.ObjectReference, 0, len(desired))
	for _, dr := range desired {
		//nolint:staticcheck // TODO(adamwg) Stop using meta.ReferenceTo after the v2.2 release.
		ref := meta.ReferenceTo(dr.Resource, dr.Resource.GetObjectKind().GroupVersionKind())

		// Observed resources carry a UID, but resourceRefs schemas have no uid
		// field.
		ref.UID = ""

		// If the XR is namespaced it can only compose resources in its own
		// namespace. Its OpenAPI schema won't allow including a namespace in
		// its resourceRefs.
		if namespaced {
			ref.Namespace = ""
		}

		refs = append(refs, *ref)
	}

	// We want to ensure our refs are stable.
	sort.Slice(refs, func(i, j int) bool {
		ri, rj := refs[i], refs[j]
		return ri.APIVersion+ri.Kind+ri.Name+ri.Namespace < rj.APIVersion+rj.Kind+rj.Name+rj.Namespace
	})

	xr.SetResourceReferences(refs)
}

func convertTarget(t fnv1.Target) CompositionTarget {
	if t == fnv1.Target_TARGET_COMPOSITE_AND_CLAIM {
		return CompositionTargetCompositeAndClaim
	}

	return CompositionTargetComposite
}

func finishSpan(span trace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}

	span.End()
}

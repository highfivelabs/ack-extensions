// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcompare "github.com/aws-controllers-k8s/runtime/pkg/compare"
	ackcondition "github.com/aws-controllers-k8s/runtime/pkg/condition"
	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	ackfeaturegate "github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	ackrequeue "github.com/aws-controllers-k8s/runtime/pkg/requeue"
	ackrt "github.com/aws-controllers-k8s/runtime/pkg/runtime"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	cctypes "github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/registry"
	"github.com/highfivelabs/ack-extensions/pkg/reconcilepolicy"
)

// PollDelay is how long the reconciler waits before asking again about a
// Cloud Control request still in progress. The reconciler never blocks a
// worker on a request: it records the request token in status and requeues.
var PollDelay = 3 * time.Second

// SHA-256 of the empty JSON object distinguishes an adoption with no
// declared write-only properties from an adoption without a baseline.
const emptyWriteOnlyDigest = "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"

// CloudControlAPI is the part of the Cloud Control client the manager uses.
type CloudControlAPI interface {
	CreateResource(context.Context, *cloudcontrol.CreateResourceInput, ...func(*cloudcontrol.Options)) (*cloudcontrol.CreateResourceOutput, error)
	GetResource(context.Context, *cloudcontrol.GetResourceInput, ...func(*cloudcontrol.Options)) (*cloudcontrol.GetResourceOutput, error)
	UpdateResource(context.Context, *cloudcontrol.UpdateResourceInput, ...func(*cloudcontrol.Options)) (*cloudcontrol.UpdateResourceOutput, error)
	DeleteResource(context.Context, *cloudcontrol.DeleteResourceInput, ...func(*cloudcontrol.Options)) (*cloudcontrol.DeleteResourceOutput, error)
	GetResourceRequestStatus(context.Context, *cloudcontrol.GetResourceRequestStatusInput, ...func(*cloudcontrol.Options)) (*cloudcontrol.GetResourceRequestStatusOutput, error)
}

type manager struct {
	t       *registry.Type
	s       *cfn.Schema
	cfg     ackcfg.Config
	log     logr.Logger
	rr      acktypes.Reconciler
	account ackv1alpha1.AWSAccountID
	region  ackv1alpha1.AWSRegion
	api     CloudControlAPI
	reader  client.Reader
}

var _ acktypes.AWSResourceManager = &manager{}

func (m *manager) typeName() *string { return aws.String(m.t.TypeName) }

// token is a Cloud Control client token: the same operation with the same
// input from the same object gets the same token, so a request retried
// after its status could not be written is not made twice. The last
// finished request's token (status SUCCESS or FAILED) is mixed in, so a
// retry after a failure is a new request, and so is a later request with
// the same input as an earlier one that succeeded: a drift put back with
// the patch of an earlier update. Without it Cloud Control would answer
// the second with the first (client-token replay) and change nothing;
// TestSecretResourcePolicy found it, 2026-11-10.
func token(r *resource, op string, body []byte) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00", r.u.GetUID(), op)
	h.Write(body)
	if q := r.request(); q.Token != "" && (q.Status == string(cctypes.OperationStatusFailed) || q.Status == string(cctypes.OperationStatusSuccess)) {
		fmt.Fprintf(h, "\x00%s", q.Token)
	}
	return hex.EncodeToString(h.Sum(nil))[:64]
}

func toRequest(ev *cctypes.ProgressEvent) request {
	if ev == nil {
		return request{}
	}
	q := request{
		Token:     aws.ToString(ev.RequestToken),
		Operation: string(ev.Operation),
		Status:    string(ev.OperationStatus),
		ErrorCode: string(ev.ErrorCode),
		Message:   aws.ToString(ev.StatusMessage),
	}
	if ev.EventTime != nil {
		q.EventTime = ev.EventTime.UTC().Format(time.RFC3339)
	}
	return q
}

func handlerError(ev *cctypes.ProgressEvent) *HandlerError {
	return &HandlerError{Operation: string(ev.Operation), Code: string(ev.ErrorCode), Message: aws.ToString(ev.StatusMessage)}
}

func inProgress(ev *cctypes.ProgressEvent) error {
	return ackrequeue.NeededAfter(
		fmt.Errorf("Cloud Control %s request %s is %s", ev.Operation, aws.ToString(ev.RequestToken), ev.OperationStatus),
		PollDelay,
	)
}

// model is the object's spec as a CloudFormation model, with write-only
// Secret references resolved, and a digest of the write-only values.
func (m *manager) model(ctx context.Context, r *resource) (map[string]any, string, error) {
	spec := cfn.Normalise(withoutReferences(m.t, r.spec())).(map[string]any)
	writeOnly := map[string]any{}
	for _, path := range m.t.SecretPaths() {
		fields := m.s.FieldPath(path)
		parent := spec
		for _, f := range fields[:len(fields)-1] {
			next, _ := parent[f].(map[string]any)
			parent = next
			if parent == nil {
				break
			}
		}
		if parent == nil {
			continue
		}
		leaf := fields[len(fields)-1]
		raw, ok := parent[leaf].(map[string]any)
		if !ok {
			continue
		}
		var ref ackv1alpha1.SecretKeyReference
		b, _ := json.Marshal(raw)
		if err := json.Unmarshal(b, &ref); err != nil {
			return nil, "", ackerr.NewTerminalError(fmt.Errorf("spec.%s: %w", strings.Join(fields, "."), err))
		}
		val, err := m.rr.SecretValueFromReference(ctx, &ref)
		if err != nil {
			return nil, "", fmt.Errorf("spec.%s: Secret %s key %s: %w", strings.Join(fields, "."), ref.Name, ref.Key, err)
		}
		parent[leaf] = val
		writeOnly[strings.Join(path, "/")] = val
	}
	for _, ptr := range m.s.WriteOnlyProperties {
		name := strings.TrimPrefix(ptr, "/properties/")
		if !strings.Contains(name, "/") {
			if v, ok := spec[cfn.FieldName(name)]; ok {
				if _, done := writeOnly[name]; !done {
					writeOnly[name] = v
				}
			}
		}
	}
	model := m.s.ToCFN(m.s.Root(), spec).(map[string]any)
	digest := ""
	if len(writeOnly) > 0 {
		b, _ := json.Marshal(writeOnly)
		sum := sha256.Sum256(b)
		digest = "sha256:" + hex.EncodeToString(sum[:])
	}
	if digest == "" && len(m.s.WriteOnlyProperties) > 0 {
		digest = emptyWriteOnlyDigest
	}
	return model, digest, nil
}

// observe fills latest from Cloud Control's model: the writable properties
// into spec (keeping desired's write-only fields, which Cloud Control never
// returns), the read-only ones into status, and the identifiers.
func (m *manager) observe(latest *resource, desired *resource, id string, props map[string]any, nestedChanged bool) {
	sets := m.s.Sets()
	names, _ := cfn.Names(m.s.Properties)
	if !latest.IsBeingDeleted() {
		spec := map[string]any{}
		for k, v := range props {
			if sets.ReadOnly.Has(cfn.Pointer(k)) || m.s.Properties[k] == nil {
				continue
			}
			spec[names.ToField[k]] = m.s.FromCFN(m.s.Properties[k], v)
		}
		dspec := desired.spec()
		// A write-only property is never returned: the object's value stands.
		for _, ptr := range m.s.WriteOnlyProperties {
			name := strings.TrimPrefix(ptr, "/properties/")
			if f := names.ToField[name]; !strings.Contains(name, "/") {
				if v, ok := dspec[f]; ok {
					spec[f] = v
				}
			}
		}
		m.keepNestedWriteOnly(spec, dspec, props, nestedChanged)
		// The references are the object's, not Cloud Control's.
		for _, ref := range m.t.References {
			if v, ok := dspec[ref.RefField]; ok {
				spec[ref.RefField] = v
			}
		}
		latest.setSpec(spec)
	}
	st := latest.status()
	arn := ""
	for k, v := range props {
		if strings.EqualFold(k, "arn") {
			arn, _ = v.(string)
		}
		if sets.ReadOnly.Has(cfn.Pointer(k)) && m.s.Properties[k] != nil {
			st[names.ToField[k]] = jsonValue(m.s.FromCFN(m.s.Properties[k], v))
		}
	}
	latest.setIdentifier(id)
	latest.setMetadata(m.account, m.region, arn)
}

// identifierFromSpec is the identifier when every primary-identifier
// property is writable and set (a name the user chose), else "".
func (m *manager) identifierFromSpec(r *resource) string {
	readOnly := m.s.Sets().ReadOnly
	var parts []string
	for _, p := range m.s.PrimaryIdentifierNames() {
		if readOnly.Covers(cfn.Pointer(p)) {
			return ""
		}
		v, ok, _ := unstructured.NestedString(r.spec(), m.s.FieldPath(strings.Split(p, "/"))...)
		if !ok || v == "" {
			return ""
		}
		parts = append(parts, v)
	}
	return strings.Join(parts, "|")
}

// ReadOne finishes a pending request if there is one, then reads the
// resource by its identifier.
func (m *manager) ReadOne(ctx context.Context, res acktypes.AWSResource) (acktypes.AWSResource, error) {
	r := res.(*resource)
	latest := r.DeepCopy().(*resource)
	// A reference refused (refuseWhenSet): terminal before anything is
	// asked of Cloud Control. Not while the object is being deleted (its
	// own resource is still deleted) or a request is in flight (finished
	// first, then refused on the next pass).
	if latest.conflict != nil && !latest.IsBeingDeleted() && !latest.request().pending() {
		latest.conflict = nil
		return m.onError(latest, r.conflict)
	}
	checkOwner := m.t.ReplacesACK != "" && !latest.IsBeingDeleted()
	checkedID := ""
	if checkOwner {
		checkedID = latest.identifier()
		if checkedID == "" {
			checkedID = m.identifierFromSpec(latest)
		}
		if checkedID != "" {
			if err := m.checkACKOwner(ctx, latest, checkedID); err != nil {
				return latest, err
			}
		}
	}
	if q := latest.request(); q.pending() {
		out, err := m.api.GetResourceRequestStatus(ctx, &cloudcontrol.GetResourceRequestStatusInput{RequestToken: aws.String(q.Token)})
		if err != nil {
			if apiCode(err) == "RequestTokenNotFoundException" {
				// Expired (Cloud Control keeps requests for a while); read
				// the resource instead. How it ended is not known, so send
				// its write-only values again.
				latest.restoreDigests()
				latest.setRequest(request{})
			} else {
				return m.onError(latest, err)
			}
		} else {
			ev := out.ProgressEvent
			latest.setRequest(toRequest(ev))
			switch ev.OperationStatus {
			case cctypes.OperationStatusFailed, cctypes.OperationStatusCancelComplete:
				// A failed update sent nothing: put the digests back, so that
				// its write-only values are sent again.
				latest.restoreDigests()
			case cctypes.OperationStatusSuccess:
				latest.dropPreviousDigests()
			}
			switch ev.OperationStatus {
			case cctypes.OperationStatusSuccess:
				if ev.Operation == cctypes.OperationDelete {
					latest.setIdentifier("")
					return latest, ackerr.NotFound
				}
				if id := aws.ToString(ev.Identifier); id != "" {
					latest.setIdentifier(id)
				}
			case cctypes.OperationStatusFailed, cctypes.OperationStatusCancelComplete:
				if ev.Operation == cctypes.OperationDelete && ev.ErrorCode == cctypes.HandlerErrorCodeNotFound {
					return latest, ackerr.NotFound
				}
				if ev.Operation == cctypes.OperationCreate {
					if m.t.EndsItself {
						// One with an identifier was started, and ended (a
						// bootstrap action failed): made again on each retry,
						// it would start and bill again. The next read reports
						// it as ended, or finds it.
						if id := aws.ToString(ev.Identifier); id != "" {
							latest.setIdentifier(id)
						}
					} else {
						latest.setIdentifier("")
					}
				}
				return m.onError(latest, handlerError(ev))
			default:
				// The event that ends a failed create may leave out the
				// identifier an earlier one gave.
				if id := aws.ToString(ev.Identifier); m.t.EndsItself && ev.Operation == cctypes.OperationCreate && id != "" {
					latest.setIdentifier(id)
				}
				return latest, inProgress(ev)
			}
		}
	}
	id := latest.identifier()
	if id == "" {
		id = m.identifierFromSpec(latest)
	}
	if id == "" {
		return latest, ackerr.NotFound
	}
	tryingAdoption := ackrt.NeedAdoption(r) && !(&descriptor{t: m.t}).IsManaged(r)
	// A completed create can supply the first identifier on this pass.
	if checkOwner && id != checkedID {
		if err := m.checkACKOwner(ctx, latest, id); err != nil {
			return latest, err
		}
	}
	out, err := m.api.GetResource(ctx, &cloudcontrol.GetResourceInput{TypeName: m.typeName(), Identifier: aws.String(id)})
	if err != nil {
		if isNotFound(err) {
			policy, _ := ackrt.GetAdoptionPolicy(r)
			if !r.IsBeingDeleted() && (ackrt.IsAdopted(r) || (tryingAdoption && policy == ackrt.AdoptionPolicy_Adopt)) {
				return latest, m.adoptedResourceMissing(latest, id)
			}
			// Only one this object made: a name in the spec is not that, nor
			// is one adopt-or-create looked for and did not find.
			if m.t.EndsItself && !r.IsBeingDeleted() && !tryingAdoption && latest.identifier() != "" {
				return latest, m.resourceEnded(latest, id)
			}
			return latest, ackerr.NotFound
		}
		return m.onError(latest, err)
	}
	var props map[string]any
	if out.ResourceDescription != nil && out.ResourceDescription.Properties != nil {
		if err := json.Unmarshal([]byte(*out.ResourceDescription.Properties), &props); err != nil {
			return m.onError(latest, fmt.Errorf("Cloud Control returned properties that are not JSON: %w", err))
		}
	}
	if out.ResourceDescription != nil && out.ResourceDescription.Identifier != nil {
		id = *out.ResourceDescription.Identifier
	}
	// Cloud Control never returns write-only values, so one inside a property
	// it does return is found changed by its digest.
	var nestedInput []byte
	if !latest.IsBeingDeleted() {
		nestedInput = m.nestedWriteOnlyInput(r)
	}
	// latest's, not r's: a request that just failed has put it back.
	recorded := nestedInput != nil && m.recorded(latest.nestedDigest())
	nestedChanged := recorded && !digestMatches(latest.nestedDigest(), nestedInput)
	m.observe(latest, r, id, props, nestedChanged)
	if nestedInput != nil && !recorded &&
		reconcilepolicy.Policy(r) == reconcilepolicy.Manage && !ackrt.IsReadOnly(r) {
		// An adopted object, or one from before these were tracked: record
		// what it declares and send nothing.
		latest.setNestedDigest(m.newDigest(nestedInput))
		if (&descriptor{t: m.t}).IsManaged(r) && string(nestedInput) != "{}" {
			message, reason := "the write-only values in spec were recorded as the ones AWS has, and were not sent: a change made to one while the controller was being upgraded must be made again", "WriteOnlyValuesRecorded"
			ackcondition.SetAdvisory(latest, corev1.ConditionTrue, &message, &reason)
		}
	}

	// Cloud Control never returns write-only values, so a changed Secret is
	// found by its digest; leaving the field out of latest makes the delta
	// see it and Update send it.
	if len(m.s.WriteOnlyProperties) > 0 && !latest.IsBeingDeleted() {
		_, digest, err := m.model(ctx, r)
		if err != nil {
			return m.onError(latest, err)
		}
		rd := &descriptor{t: m.t}
		adopting := m.cfg.FeatureGates.IsEnabled(ackfeaturegate.ResourceAdoption) &&
			!rd.IsManaged(r) && ackrt.NeedAdoption(r)
		if latest.digest() == "" && (adopting || ackrt.IsAdopted(r)) &&
			reconcilepolicy.Policy(r) == reconcilepolicy.Manage && !ackrt.IsReadOnly(r) {
			// AWS cannot verify these values. Take the declared values as
			// the adoption baseline and send only later changes.
			latest.setDigest(digest)
		} else if digest != emptyWriteOnlyDigest && digest != latest.digest() {
			spec := latest.spec()
			names, _ := cfn.Names(m.s.Properties)
			sets := m.s.Sets()
			for _, ptr := range m.s.WriteOnlyProperties {
				name := strings.Split(strings.TrimPrefix(ptr, "/properties/"), "/")[0]
				if sets.CreateOnly.Has(cfn.Pointer(name)) {
					continue
				}
				f := names.ToField[name]
				delete(spec, f)
				// A property AWS returns with a write-only value inside keeps
				// what AWS returned, without that value: what is declared
				// still differs, and a create-only value AWS has is not taken
				// for one to add.
				if v, ok := props[name]; ok && !sets.WriteOnly.Has(cfn.Pointer(name)) {
					spec[f] = m.s.FromCFN(m.s.Properties[name], withoutNestedWriteOnly(m.s, name, v))
				}
			}
			latest.setSpec(spec)
		}
	}
	if err := m.checkHiddenFixed(r, latest); err != nil {
		return m.onError(latest, err)
	}
	return m.onSuccess(latest)
}

// Create asks Cloud Control to create the resource and returns at once:
// done, failed, or in progress with the request token in status.
func (m *manager) Create(ctx context.Context, res acktypes.AWSResource) (acktypes.AWSResource, error) {
	r := res.(*resource)
	out := r.DeepCopy().(*resource)
	model, digest, err := m.model(ctx, r)
	if err != nil {
		return m.onError(out, err)
	}
	body, _ := json.Marshal(model)
	o, err := m.api.CreateResource(ctx, &cloudcontrol.CreateResourceInput{
		TypeName: m.typeName(), DesiredState: aws.String(string(body)), ClientToken: aws.String(token(r, "create", body)),
	})
	if err != nil {
		return m.onError(out, err)
	}
	ev := o.ProgressEvent
	out.setRequest(toRequest(ev))
	out.setDigest(digest)
	if input := m.nestedWriteOnlyInput(r); input != nil {
		out.setNestedDigest(m.newDigest(input))
	}
	out.setFixedDigest(m.hiddenFixedDigest(r))
	out.setIdentifier(aws.ToString(ev.Identifier))
	out.setMetadata(m.account, m.region, "")
	switch ev.OperationStatus {
	case cctypes.OperationStatusSuccess:
		return m.onSuccess(out)
	case cctypes.OperationStatusFailed:
		return m.onError(out, handlerError(ev))
	}
	// The runtime then calls ReadOne, which asks about the request.
	return out, ackerr.WrapPostCreateError(inProgress(ev))
}

// Update sends a JSON Patch of what differs (Patch has the rules).
func (m *manager) Update(ctx context.Context, desiredRes, latestRes acktypes.AWSResource, _ *ackcompare.Delta) (acktypes.AWSResource, error) {
	desired, latest := desiredRes.(*resource), latestRes.(*resource)
	desired = desired.withServerTags(latest)
	out := desired.DeepCopy().(*resource)
	out.SetStatus(latest)
	id := latest.identifier()
	if id == "" {
		return m.onError(out, fmt.Errorf("no Cloud Control identifier to update"))
	}
	model, digest, err := m.model(ctx, desired)
	if err != nil {
		return m.onError(out, err)
	}
	observed := m.s.ToCFN(m.s.Root(), cfn.Normalise(withoutReferences(m.t, latest.spec()))).(map[string]any)
	KeepScaledSizes(m.s.TypeName, model, observed)
	ops, err := Patch(m.s, model, observed, digest != latest.digest())
	if err != nil {
		return m.onError(out, err)
	}
	// An object made here keeps its adoption policy but is never marked
	// adopted. Refused before the digest is stored: nothing was sent.
	adopted := ackrt.IsAdopted(desired) || ackrt.NeedAdoption(desired) && !(&descriptor{t: m.t}).IsManaged(desired)
	if len(ops) > 0 && adopted {
		if err := undeclaredOnceAdopted(m.t.TypeName, model); err != nil {
			return m.onError(out, err)
		}
	}
	out.setDigest(digest)
	// The object's spec before the server's tags are laid over it, as ReadOne
	// has it.
	if input := m.nestedWriteOnlyInput(desiredRes.(*resource)); input != nil &&
		(!m.recorded(latest.nestedDigest()) || !digestMatches(latest.nestedDigest(), input)) {
		out.setNestedDigest(m.newDigest(input))
	}
	if len(ops) == 0 {
		return m.onSuccess(out)
	}
	body, _ := json.Marshal(ops)
	o, err := m.api.UpdateResource(ctx, &cloudcontrol.UpdateResourceInput{
		TypeName: m.typeName(), Identifier: aws.String(id), PatchDocument: aws.String(string(body)),
		ClientToken: aws.String(token(desired, "update", body)),
	})
	if err != nil {
		out.setDigest(latest.digest())
		out.setNestedDigest(latest.nestedDigest())
		return m.onError(out, err)
	}
	ev := o.ProgressEvent
	out.setRequest(toRequest(ev))
	switch ev.OperationStatus {
	case cctypes.OperationStatusSuccess:
		return m.onSuccess(out)
	case cctypes.OperationStatusFailed:
		out.setDigest(latest.digest())
		out.setNestedDigest(latest.nestedDigest())
		return m.onError(out, handlerError(ev))
	}
	out.setPreviousDigests(latest.digest(), latest.nestedDigest())
	return out, inProgress(ev)
}

// Delete asks Cloud Control to delete the resource. In progress, the
// request token goes to status and ReadOne finishes it on the next pass.
// A type marked neverDelete (cloudcontrol/types.yaml) is never deleted:
// the object goes and the resource stays, as with ACK's
// deletion-policy: retain, whatever the object's annotations say.
func (m *manager) Delete(ctx context.Context, res acktypes.AWSResource) (acktypes.AWSResource, error) {
	r := res.(*resource)
	id := r.identifier()
	if id == "" {
		return nil, nil
	}
	if m.t.NeverDelete {
		m.log.Info("kept in AWS: the type is never deleted", "type", m.t.TypeName, "identifier", id)
		return nil, nil
	}
	out := r.DeepCopy().(*resource)
	if m.t.ReplacesACK != "" {
		if err := m.checkACKOwner(ctx, out, id); err != nil {
			return out, err
		}
	}
	o, err := m.api.DeleteResource(ctx, &cloudcontrol.DeleteResourceInput{
		TypeName: m.typeName(), Identifier: aws.String(id), ClientToken: aws.String(token(r, "delete", []byte(id))),
	})
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return m.onError(out, err)
	}
	ev := o.ProgressEvent
	out.setRequest(toRequest(ev))
	switch ev.OperationStatus {
	case cctypes.OperationStatusSuccess:
		return nil, nil
	case cctypes.OperationStatusFailed:
		if ev.ErrorCode == cctypes.HandlerErrorCodeNotFound {
			return nil, nil
		}
		return m.onError(out, handlerError(ev))
	}
	return out, inProgress(ev)
}

func (m *manager) ARNFromName(string) string { return "" }

func (m *manager) LateInitialize(_ context.Context, latest acktypes.AWSResource) (acktypes.AWSResource, error) {
	return latest, nil
}

// IsSynced is false while a Cloud Control request is in progress.
func (m *manager) IsSynced(_ context.Context, res acktypes.AWSResource) (bool, error) {
	return !res.(*resource).request().pending(), nil
}

// EnsureTags adds ACK's default tags (--resource-tags) to the type's tag
// property, when it is a top-level list of Key/Value objects.
func (m *manager) EnsureTags(_ context.Context, res acktypes.AWSResource, md acktypes.ServiceControllerMetadata) error {
	tp := m.s.TagProperty()
	if tp == "" {
		return nil
	}
	r := res.(*resource)
	defaults := ackrt.GetDefaultTags(&m.cfg, r.u, md)
	if len(defaults) == 0 {
		return nil
	}
	spec := r.spec()
	f := cfn.FieldName(tp)
	declared, _ := spec[f].([]any)
	r.versionDefaults = nil
	for _, k := range reconcilepolicy.VersionTagKeys(m.cfg.ResourceTags) {
		if _, defaulted := defaults[k]; !defaulted {
			continue
		}
		i := tagIndex(declared, k)
		if i == -1 {
			r.versionDefaults = append(r.versionDefaults, k)
		}
	}
	// An adopted resource's tags are the server's until the object lists
	// them: the defaults alone would be the whole list, and an update would
	// remove the resource's tags. They are laid over the server's instead,
	// once those are read (withServerTags).
	if _, listed := spec[f]; !listed && r.u.GetAnnotations()[ackv1alpha1.AnnotationAdoptionPolicy] == string(ackrt.AdoptionPolicy_Adopt) {
		r.unlistedDefaults = defaults
		return nil
	}
	spec[f] = withTags(spec[f], defaults, false)
	r.setSpec(spec)
	return nil
}

// withTags adds the default tags to a tag list: a key already there keeps
// its value unless overwrite.
func withTags(list any, defaults map[string]string, overwrite bool) []any {
	existing, _ := list.([]any)
	existing = slices.Clone(existing)
	have := map[string]int{}
	for i, t := range existing {
		if tm, ok := t.(map[string]any); ok {
			k, _ := tm["key"].(string)
			have[k] = i
		}
	}
	// In key order: defaults is a map, and a list built in its iteration
	// order would differ from one reconcile to the next.
	keys := make([]string, 0, len(defaults))
	for k := range defaults {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		tag := map[string]any{"key": k, "value": defaults[k]}
		switch i, ok := have[k]; {
		case !ok:
			existing = append(existing, tag)
		case overwrite:
			existing[i] = tag
		}
	}
	return existing
}

func tagIndex(tags []any, key string) int {
	for i, tag := range tags {
		if entry, ok := tag.(map[string]any); ok && entry["key"] == key {
			return i
		}
	}
	return -1
}

// withServerTags supplies omitted adopted tags from AWS and treats each
// default derived from the controller version as a creation-time tag.
func (r *resource) withServerTags(latest *resource) *resource {
	if r.unlistedDefaults == nil && len(r.versionDefaults) == 0 {
		return r
	}
	f := cfn.FieldName(r.schema().TagProperty())
	out := r.DeepCopy().(*resource)
	spec := out.spec()
	server, _ := latest.spec()[f].([]any)
	if r.unlistedDefaults != nil {
		defaults := maps.Clone(r.unlistedDefaults)
		for _, k := range r.versionDefaults {
			delete(defaults, k)
		}
		spec[f] = withTags(server, defaults, true)
	} else {
		tags, _ := spec[f].([]any)
		for _, k := range r.versionDefaults {
			i := tagIndex(tags, k)
			if i < 0 {
				continue
			}
			if j := tagIndex(server, k); j >= 0 {
				tags[i] = server[j]
			} else {
				tags = slices.Delete(tags, i, i+1)
			}
		}
		if len(tags) == 0 && len(server) == 0 {
			delete(spec, f)
		} else {
			spec[f] = tags
		}
	}
	out.setSpec(spec)
	return out
}

// FilterSystemTags drops ACK's default tags and aws: tags from the tag
// property, so they are not written into the object's spec.
func (m *manager) FilterSystemTags(res acktypes.AWSResource, systemTags []string) {
	tp := m.s.TagProperty()
	if tp == "" || res == nil {
		return
	}
	r := res.(*resource)
	spec := r.spec()
	f := cfn.FieldName(tp)
	existing, ok := spec[f].([]any)
	if !ok {
		return
	}
	drop := map[string]bool{}
	for _, k := range systemTags {
		drop[strings.SplitN(k, "=", 2)[0]] = true
	}
	var kept []any
	for _, t := range existing {
		tm, _ := t.(map[string]any)
		k, _ := tm["key"].(string)
		if drop[k] || strings.HasPrefix(k, "aws:") {
			continue
		}
		kept = append(kept, t)
	}
	if len(kept) == 0 {
		delete(spec, f)
	} else {
		spec[f] = kept
	}
	r.setSpec(spec)
}

// onError and onSuccess set ACK.Terminal and ACK.Recoverable as ACK's
// generated managers do.
func (m *manager) onError(r *resource, err error) (acktypes.AWSResource, error) {
	err = classify(err)
	var requeue *ackrequeue.RequeueNeededAfter
	if errors.As(err, &requeue) {
		return r, err
	}
	r = m.conditions(r, err)
	for _, c := range r.Conditions() {
		if c.Type == ackv1alpha1.ConditionTypeTerminal && c.Status == corev1.ConditionTrue {
			return r, ackerr.Terminal
		}
	}
	return r, err
}

func (m *manager) onSuccess(r *resource) (acktypes.AWSResource, error) {
	return m.conditions(r, nil), nil
}

func (m *manager) conditions(r *resource, err error) *resource {
	out := r.DeepCopy().(*resource)
	cs := out.Conditions()
	var terminal, recoverable *ackv1alpha1.Condition
	for _, c := range cs {
		switch c.Type {
		case ackv1alpha1.ConditionTypeTerminal:
			terminal = c
		case ackv1alpha1.ConditionTypeRecoverable:
			recoverable = c
		}
	}
	var te *ackerr.TerminalError
	if errors.As(err, &te) {
		if terminal == nil {
			terminal = &ackv1alpha1.Condition{Type: ackv1alpha1.ConditionTypeTerminal}
			cs = append(cs, terminal)
		}
		msg := err.Error()
		terminal.Status, terminal.Message = corev1.ConditionTrue, &msg
	} else {
		if terminal != nil {
			terminal.Status, terminal.Message = corev1.ConditionFalse, nil
		}
		if err != nil {
			if recoverable == nil {
				recoverable = &ackv1alpha1.Condition{Type: ackv1alpha1.ConditionTypeRecoverable}
				cs = append(cs, recoverable)
			}
			msg := err.Error()
			recoverable.Status, recoverable.Message = corev1.ConditionTrue, &msg
		} else if recoverable != nil {
			recoverable.Status, recoverable.Message = corev1.ConditionFalse, nil
		}
	}
	out.ReplaceConditions(cs)
	return out
}

// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

// Package reconcilepolicy is the fence and the observe-only mode of every
// kind this repository runs (the ACK-generated managers and the Cloud
// Control manager), set per object by one annotation,
// krm.hfl.dev/reconcile-policy:
//
//   - manage (or no annotation): ACK's reconciler as upstream has it.
//   - pause: no AWS call at all, read or write. The object gets a Paused
//     condition (True) and Ready False with reason Paused. Deleting it
//     waits with the finalizer unless its deletion policy is retain
//     (services.k8s.aws/deletion-policy) or abandon
//     (krm.hfl.dev/deletion-policy), which send nothing.
//   - observe: reads only. The read is compared with the declared spec by
//     the kind's own delta (the one ACK updates from); the fields that
//     differ are listed in ACK.ResourceSynced and Ready (False, reason
//     Drifted), and both are True (reason Observed) at zero diff. Nothing
//     is created, updated, tagged or deleted.
//
// Any other value holds the object as pause does (no call), with reason
// UnknownReconcilePolicy and a message naming the value: a value is never
// guessed at.
//
// ACK's own services.k8s.aws/read-only annotation keeps working as
// upstream has it.
//
// The deletion policy shared with the other providers' extensions,
// krm.hfl.dev/deletion-policy, is read beside ACK's own:
//
//   - delete (or no annotation): ACK's deletion policy decides, as
//     upstream has it (services.k8s.aws/deletion-policy on the object,
//     then the namespace's, then the controller's --deletion-policy).
//   - abandon: deleting the object makes no AWS call, read or write, and
//     removes the finalizer; the AWS resource stays. It is ACK's retain
//     under the shared name, and it wins over every ACK setting, the
//     object's services.k8s.aws/deletion-policy: delete included: of two
//     policies that disagree, the one that leaves the resource is kept.
//     It applies whatever the reconcile policy, so a paused or observed
//     object is released by it with no call.
//
// Any other value holds the delete (no call; the finalizer stays) with
// reason UnknownDeletionPolicy, until the value is fixed. The wrapper sees
// the value only on ACK's delete path, that is when ACK's own deletion
// policy is delete: under ACK's retain the object is released with no
// call whatever the value.
//
// The managers of this repository read it; ACK's own controllers do not.
//
// The managers apply it by wrapping their resource manager factories
// (Wrap), outside the version-slot guard, so a paused object does not
// reach the guard's read either. ACK's runtime is not patched: every
// AWS call the reconciler makes goes through the resource manager.
package reconcilepolicy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcompare "github.com/aws-controllers-k8s/runtime/pkg/compare"
	ackcondition "github.com/aws-controllers-k8s/runtime/pkg/condition"
	ackcfg "github.com/aws-controllers-k8s/runtime/pkg/config"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	ackmetrics "github.com/aws-controllers-k8s/runtime/pkg/metrics"
	ackrequeue "github.com/aws-controllers-k8s/runtime/pkg/requeue"
	acktypes "github.com/aws-controllers-k8s/runtime/pkg/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// Annotation sets what the controller may do while the object exists.
	Annotation = "krm.hfl.dev/reconcile-policy"

	Manage  = "manage"
	Observe = "observe"
	Pause   = "pause"

	// ConditionTypePaused is True on a paused object.
	ConditionTypePaused ackv1alpha1.ConditionType = "Paused"

	ReasonPaused        = "Paused"
	ReasonUnknown       = "UnknownReconcilePolicy"
	ReasonDrifted       = "Drifted"
	ReasonObserved      = "Observed"
	ReasonNotFound      = "NotFound"
	ReasonWriteRefused  = "WriteRefused"
	ReasonTenantRole    = "TenantRoleRequired"
	ReasonUnknownDelete = "UnknownDeletionPolicy"
	reconcilePolicyName = "reconcile-policy"
)

// DeletionPolicyAnnotation is the deletion policy shared with the other
// providers' extensions: delete (the default) or abandon.
const DeletionPolicyAnnotation = "krm.hfl.dev/deletion-policy"

const (
	Delete  = "delete"
	Abandon = "abandon"
)

// DeletionPolicy is an object's krm.hfl.dev/deletion-policy: Delete,
// Abandon, or the unknown value as written.
func DeletionPolicy(res acktypes.AWSResource) string {
	if res == nil || res.MetaObject() == nil {
		return Delete
	}
	return DeletionPolicyOf(res.MetaObject())
}

// DeletionPolicyOf is obj's krm.hfl.dev/deletion-policy: Delete, Abandon,
// or the unknown value as written. Extensions read it here too.
func DeletionPolicyOf(obj metav1.Object) string {
	v, ok := obj.GetAnnotations()[DeletionPolicyAnnotation]
	if !ok || v == Delete {
		return Delete
	}
	return v
}

// deleting reports whether res is being deleted, with its shared
// deletion policy (an empty value written is unknown, not delete).
func deleting(res acktypes.AWSResource) (string, bool) {
	if res == nil || !res.IsBeingDeleted() {
		return "", false
	}
	return DeletionPolicy(res), true
}

// heldDelete is what the delete path of an object with an unknown
// krm.hfl.dev/deletion-policy gets: no call, and a requeue.
func heldDelete(res acktypes.AWSResource, policy string) (acktypes.AWSResource, error) {
	out := res.DeepCopy()
	reason := ReasonUnknownDelete
	msg := fmt.Sprintf("unknown %s %q (want %s or %s): the delete waits, no AWS call is made", DeletionPolicyAnnotation, policy, Delete, Abandon)
	ackcondition.SetSynced(out, corev1.ConditionFalse, &msg, &reason)
	return out, ackrequeue.NeededAfter(fmt.Errorf("%w: %s", errHeld, reason), HeldRetry)
}

// HeldRetry is how often a paused or held object is looked at again: no
// call is made, and ACK does not reconcile on an annotation change, so the
// requeue is how an unpause is noticed.
var HeldRetry = 30 * time.Second

// ObserveResync is how often an observed object is read again.
var ObserveResync = 5 * time.Minute

// errHeld is wrapped in the requeue a held object returns; ACK logs it.
var errHeld = errors.New("held by " + Annotation)

// Policy is an object's reconcile policy: Manage, Observe, Pause, or the
// unknown value as written.
func Policy(res acktypes.AWSResource) string {
	if res == nil || res.MetaObject() == nil {
		return Manage
	}
	v, ok := res.MetaObject().GetAnnotations()[Annotation]
	if !ok || v == Manage {
		return Manage
	}
	return v
}

// RequireTenantRoleEnv is set by the operator on managers running beside ACK.
const RequireTenantRoleEnv = "ACK_EXT_REQUIRE_TENANT_ROLE"

// RequiresTenantRole reports whether the manager may use only selected tenant roles.
func RequiresTenantRole() bool {
	return os.Getenv(RequireTenantRoleEnv) == "true"
}

// Wrap applies the reconcile policy to every factory's managers.
func Wrap(factories []acktypes.AWSResourceManagerFactory) []acktypes.AWSResourceManagerFactory {
	out := make([]acktypes.AWSResourceManagerFactory, len(factories))
	requireTenantRole := RequiresTenantRole()
	for i, f := range factories {
		out[i] = &factory{AWSResourceManagerFactory: f, requireTenantRole: requireTenantRole}
	}
	return out
}

type factory struct {
	acktypes.AWSResourceManagerFactory
	requireTenantRole bool
}

func (f *factory) ManagerFor(
	cfg ackcfg.Config, clientcfg aws.Config, log logr.Logger, m *ackmetrics.Metrics, rr acktypes.Reconciler,
	id ackv1alpha1.AWSAccountID, region ackv1alpha1.AWSRegion, roleARN ackv1alpha1.AWSResourceName,
) (acktypes.AWSResourceManager, error) {
	rm, err := f.AWSResourceManagerFactory.ManagerFor(cfg, clientcfg, log, m, rr, id, region, roleARN)
	if err != nil {
		return rm, err
	}
	w := &manager{
		AWSResourceManager: rm, rd: f.ResourceDescriptor(), versionTagKeys: VersionTagKeys(cfg.ResourceTags),
		tenantRoleMissing: f.requireTenantRole && roleARN == "",
	}
	// The runtime looks for ReferenceEnsurer on the manager; keep it.
	if e, ok := rm.(acktypes.ReferenceEnsurer); ok {
		return &ensurer{manager: w, e: e}, nil
	}
	return w, nil
}

type manager struct {
	acktypes.AWSResourceManager
	rd                  acktypes.AWSResourceDescriptor
	versionTagKeys      []string
	implicitVersionTags []string
	tenantRoleMissing   bool
}

type ensurer struct {
	*manager
	e acktypes.ReferenceEnsurer
}

func (e *ensurer) EnsureReferences(desired, latest acktypes.AWSResource) acktypes.AWSResource {
	return e.e.EnsureReferences(desired, latest)
}

// held marks a copy of res for a paused object or an unknown policy and
// returns it with the requeue that keeps it looked at. No call is made.
func held(res acktypes.AWSResource, policy string) (acktypes.AWSResource, error) {
	out := res.DeepCopy()
	reason, msg := ReasonPaused, "paused by "+Annotation+": no AWS call is made"
	if policy != Pause {
		reason = ReasonUnknown
		msg = fmt.Sprintf("unknown %s %q (want %s, %s or %s): held, no AWS call is made", Annotation, policy, Manage, Observe, Pause)
	}
	if policy == Pause {
		setCondition(out, ConditionTypePaused, corev1.ConditionTrue, reason, msg)
	}
	ackcondition.SetSynced(out, corev1.ConditionFalse, &msg, &reason)
	return out, ackrequeue.NeededAfter(fmt.Errorf("%w: %s", errHeld, reason), HeldRetry)
}

// refused is what a write gets under observe, pause or an unknown policy:
// the object unchanged but for the condition, and a requeue.
func refused(res acktypes.AWSResource, policy, what string) (acktypes.AWSResource, error) {
	if policy != Observe {
		return held(res, policy)
	}
	out := res.DeepCopy()
	reason := ReasonWriteRefused
	msg := fmt.Sprintf("%s refused: %s is %s, nothing is written", what, Annotation, Observe)
	ackcondition.SetSynced(out, corev1.ConditionFalse, &msg, &reason)
	return out, ackrequeue.NeededAfter(fmt.Errorf("%w: %s", errHeld, msg), HeldRetry)
}

func holdForTenantRole(res acktypes.AWSResource) (acktypes.AWSResource, error) {
	out := res.DeepCopy()
	reason := ReasonTenantRole
	msg := "no tenant IAM role selected by CARM or IAMRoleSelector; controller identity is disabled for resource calls"
	ackcondition.SetSynced(out, corev1.ConditionFalse, &msg, &reason)
	return out, ackrequeue.NeededAfter(errors.New(msg), HeldRetry)
}

func (m *manager) ResolveReferences(ctx context.Context, reader client.Reader, res acktypes.AWSResource) (acktypes.AWSResource, bool, error) {
	if m.tenantRoleMissing {
		return res, false, nil
	}
	return m.AWSResourceManager.ResolveReferences(ctx, reader, res)
}

// ReadOne makes no call when paused or held. Under observe it reads, then
// reports the drift and stops the reconcile there, so nothing after the
// read (create, update, late initialization) runs.
func (m *manager) ReadOne(ctx context.Context, res acktypes.AWSResource) (acktypes.AWSResource, error) {
	if d, ok := deleting(res); ok && d != Delete {
		// The delete path reads before Delete. abandon reads nothing, and
		// the unchanged object leaves the pre-delete sync no diff. An
		// unknown value reads nothing either and is held by Delete: the
		// runtime keeps the object Delete returns (with its condition),
		// where an error from this read would drop it.
		return res.DeepCopy(), nil
	}
	p := Policy(res)
	if m.tenantRoleMissing && (p == Manage || p == Observe) {
		return holdForTenantRole(res)
	}
	switch p {
	case Manage:
		latest, err := m.AWSResourceManager.ReadOne(ctx, res)
		if err == nil && latest != nil {
			m.restoreVersionTags(res, latest)
		}
		return latest, err
	case Observe:
		latest, err := m.AWSResourceManager.ReadOne(ctx, res)
		if errors.Is(err, ackerr.NotFound) {
			// The runtime would create it; observe never does.
			out := res.DeepCopy()
			reason, msg := ReasonNotFound, "observed: the AWS resource was not found; nothing is created under "+Annotation+" "+Observe
			ackcondition.SetSynced(out, corev1.ConditionFalse, &msg, &reason)
			return out, ackrequeue.NeededAfter(fmt.Errorf("%w: not found", errHeld), ObserveResync)
		}
		if err != nil || latest == nil {
			return latest, err
		}
		if res.IsBeingDeleted() {
			// The delete path reads, then calls Delete, which refuses.
			return latest, nil
		}
		m.restoreVersionTags(res, latest)
		return m.report(res, latest)
	default:
		return held(res, p)
	}
}

// report sets the drift between the declared spec and the read on latest.
func (m *manager) report(desired, latest acktypes.AWSResource) (acktypes.AWSResource, error) {
	fields := Drift(m.rd, desired, latest)
	if len(fields) == 0 {
		reason, msg := ReasonObserved, "observed: AWS matches the declared spec; nothing is written under "+Annotation+" "+Observe
		ackcondition.SetSynced(latest, corev1.ConditionTrue, &msg, &reason)
		return latest, ackrequeue.NeededAfter(nil, ObserveResync)
	}
	reason := ReasonDrifted
	msg := "observed: AWS differs from the declared spec at " + strings.Join(fields, ", ") + "; nothing is written under " + Annotation + " " + Observe
	ackcondition.SetSynced(latest, corev1.ConditionFalse, &msg, &reason)
	return latest, ackrequeue.NeededAfter(fmt.Errorf("%w: drifted", errHeld), ObserveResync)
}

// Drift is the sorted list of fields where latest differs from desired by
// the kind's delta (the one ACK updates from), less those the declared
// spec leaves unset: an unset field is AWS's to fill (a default, a
// late-initialized value), not drift.
func Drift(rd acktypes.AWSResourceDescriptor, desired, latest acktypes.AWSResource) []string {
	delta := rd.Delta(desired, latest)
	if delta == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, d := range delta.Differences {
		if isUnset(d.A) {
			continue
		}
		p := pathString(d.Path)
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func isUnset(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		return rv.IsNil()
	}
	return false
}

func pathString(p ackcompare.Path) string {
	b, err := json.Marshal(p)
	if err != nil {
		return "?"
	}
	var v struct{ Parts []string }
	if json.Unmarshal(b, &v) != nil {
		return "?"
	}
	return strings.Join(v.Parts, ".")
}

func (m *manager) Create(ctx context.Context, res acktypes.AWSResource) (acktypes.AWSResource, error) {
	if p := Policy(res); p != Manage {
		return refused(res, p, "create")
	}
	if m.tenantRoleMissing {
		return holdForTenantRole(res)
	}
	return m.AWSResourceManager.Create(ctx, res)
}

func (m *manager) Update(ctx context.Context, desired, latest acktypes.AWSResource, delta *ackcompare.Delta) (acktypes.AWSResource, error) {
	if d, ok := deleting(desired); ok && d != Delete {
		// The pre-delete sync writes nothing to a resource left behind,
		// nor while the delete is held.
		return latest, nil
	}
	if p := Policy(desired); p != Manage {
		return refused(latest, p, "update")
	}
	if m.tenantRoleMissing {
		return holdForTenantRole(latest)
	}
	return m.AWSResourceManager.Update(ctx, desired, latest, delta)
}

func (m *manager) Delete(ctx context.Context, observed acktypes.AWSResource) (acktypes.AWSResource, error) {
	switch d := DeletionPolicy(observed); d {
	case Delete:
	case Abandon:
		// Nothing is sent; the runtime then removes the finalizer.
		return observed, nil
	default:
		return heldDelete(observed, d)
	}
	if p := Policy(observed); p != Manage {
		return refused(observed, p, "delete")
	}
	if m.tenantRoleMissing {
		return holdForTenantRole(observed)
	}
	return m.AWSResourceManager.Delete(ctx, observed)
}

// LateInitialize reads AWS in the generated managers; only manage does.
func (m *manager) LateInitialize(ctx context.Context, res acktypes.AWSResource) (acktypes.AWSResource, error) {
	if m.tenantRoleMissing || Policy(res) != Manage {
		return res, nil
	}
	return m.AWSResourceManager.LateInitialize(ctx, res)
}

// IsSynced may read AWS in hand-written managers; a held object is not.
func (m *manager) IsSynced(ctx context.Context, res acktypes.AWSResource) (bool, error) {
	if m.tenantRoleMissing {
		return false, nil
	}
	switch Policy(res) {
	case Manage, Observe:
		return m.AWSResourceManager.IsSynced(ctx, res)
	}
	return false, nil
}

// setCondition sets one condition of type t on res, replacing any of that
// type.
func setCondition(res acktypes.AWSResource, t ackv1alpha1.ConditionType, status corev1.ConditionStatus, reason, msg string) {
	conds := res.Conditions()
	var c *ackv1alpha1.Condition
	for _, x := range conds {
		if x.Type == t {
			c = x
		}
	}
	if c == nil {
		c = &ackv1alpha1.Condition{Type: t}
		conds = append(conds, c)
	}
	now := metav1.Now()
	c.LastTransitionTime = &now
	c.Status = status
	c.Reason = &reason
	c.Message = &msg
	res.ReplaceConditions(conds)
}

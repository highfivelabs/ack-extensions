// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package data_lake_settings

// Hand-written hooks of DataLakeSettings, an account's Lake Formation
// settings in one Region (docs/plan.md, section 6.54). PutDataLakeSettings
// replaces every setting, and one left out of the call is emptied, so every
// write starts from the settings as they are and changes only what the
// object sets. planList follows Organization's
// (services/organizations/pkg/resource/organization/hooks.go).

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackcompare "github.com/aws-controllers-k8s/runtime/pkg/compare"
	ackfeaturegate "github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	ackrt "github.com/aws-controllers-k8s/runtime/pkg/runtime"
	ackrtlog "github.com/aws-controllers-k8s/runtime/pkg/runtime/log"
	"github.com/aws/aws-sdk-go-v2/aws"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/lakeformation"
	svcsdktypes "github.com/aws/aws-sdk-go-v2/service/lakeformation/types"

	"github.com/highfivelabs/ack-extensions/pkg/reconcilepolicy"
	svcapitypes "github.com/highfivelabs/ack-extensions/services/lakeformation/apis/v1alpha1"
)

// iamAllowedPrincipals is the group whose ALL grant on a new database or
// table leaves access to it to IAM alone.
const iamAllowedPrincipals = "IAM_ALLOWED_PRINCIPALS"

// made is whether this object has put the settings once.
func made(ko *svcapitypes.DataLakeSettings) bool {
	return ko.Status.ACKResourceMetadata != nil && ko.Status.ACKResourceMetadata.ARN != nil
}

// notMade is the read's check for its required fields
// (custom_check_required_fields_missing_method). An account always has
// settings, so until the object has put them once its read finds nothing
// and the create takes them over; where the runtime never creates, the read
// looks anyway (reconcilepolicy.FindsSingleton).
func (rm *resourceManager) notMade(r *resource) bool {
	return !reconcilepolicy.FindsSingleton(rm.cfg.FeatureGates, &resourceDescriptor{}, r, made(r.ko))
}

// takesOn is whether a read of r makes the entries it lists the object's
// own: only where ACK manages the object and may write to it. An object
// that observes, or is read-only, has put nothing there, and must not
// remove another's entry once it does manage.
func (rm *resourceManager) takesOn(r *resource) bool {
	return (&resourceDescriptor{}).IsManaged(r) && reconcilepolicy.Policy(r) == reconcilepolicy.Manage &&
		(!rm.cfg.FeatureGates.IsEnabled(ackfeaturegate.ReadOnlyResources) || !ackrt.IsReadOnly(r))
}

// setARN names the settings. Lake Formation has no ARN for them, so this is
// an ARN of the manager's form with a fixed name: the kind's identifier
// (is_arn_primary_key) and the mark that the object has put the settings,
// never sent to AWS.
func (rm *resourceManager) setARN(ko *svcapitypes.DataLakeSettings) {
	if ko.Status.ACKResourceMetadata == nil {
		ko.Status.ACKResourceMetadata = &ackv1alpha1.ResourceMetadata{}
	}
	arn := ackv1alpha1.AWSResourceName(rm.ARNFromName("data-lake-settings"))
	ko.Status.ACKResourceMetadata.ARN = &arn
}

// takeOver is the create: the account's settings with the object's put on
// top. It always returns the object or an error, so the generated create,
// which would send only what the object sets, never runs.
func (rm *resourceManager) takeOver(ctx context.Context, desired *resource) (created *resource, err error) {
	rlog := ackrtlog.FromContext(ctx)
	exit := rlog.Trace("rm.takeOver")
	defer func() { exit(err) }()

	ko := desired.ko.DeepCopy()
	rm.setStatusDefaults(ko)
	disown(ko)
	if err = rm.put(ctx, ko); err != nil {
		return nil, err
	}
	rm.setARN(ko)
	return &resource{ko}, nil
}

// disown empties the owned status lists: an object taking the settings over
// has put nothing in them yet.
func disown(ko *svcapitypes.DataLakeSettings) {
	for _, l := range lists(ko, &svcsdktypes.DataLakeSettings{}) {
		*l.owned = nil
	}
}

// customUpdate is the update.
func (rm *resourceManager) customUpdate(
	ctx context.Context,
	desired *resource,
	latest *resource,
	_ *ackcompare.Delta,
) (updated *resource, err error) {
	rlog := ackrtlog.FromContext(ctx)
	exit := rlog.Trace("rm.customUpdate")
	defer func() { exit(err) }()

	// The read's status: it owns what it found listed.
	ko := desired.ko.DeepCopy()
	latest.ko.Status.DeepCopyInto(&ko.Status)
	if err = rm.put(ctx, ko); err != nil {
		return nil, err
	}
	return &resource{ko}, nil
}

// put reads the settings, applies the object's to them and writes them back
// when that changed something. Lake Formation has no version to write
// against: a change someone else makes between the two calls is lost, so
// they are made one after the other. The log has each setting's old and new
// value, since nothing else keeps the old one.
func (rm *resourceManager) put(ctx context.Context, ko *svcapitypes.DataLakeSettings) error {
	resp, err := rm.sdkapi.GetDataLakeSettings(ctx, &svcsdk.GetDataLakeSettingsInput{})
	rm.metrics.RecordAPICall("READ_ONE", "GetDataLakeSettings", err)
	if err != nil {
		return err
	}
	if resp.DataLakeSettings == nil {
		// Writing without them would empty what the object does not set.
		return errors.New("no settings to change in Lake Formation's answer")
	}
	settings, changes := apply(ko, *resp.DataLakeSettings)
	if len(changes) == 0 {
		return nil
	}
	ackrtlog.FromContext(ctx).Info("changing the account's Lake Formation settings", "changes", changes)
	_, err = rm.sdkapi.PutDataLakeSettings(ctx, &svcsdk.PutDataLakeSettingsInput{DataLakeSettings: &settings})
	rm.metrics.RecordAPICall("UPDATE", "PutDataLakeSettings", err)
	return err
}

// list is one additive list: its name, the spec's, the two status lists beside it,
// and the setting's in Lake Formation.
type list struct {
	name                   string
	spec, owned, unmanaged *[]*string
	current                []string
	set                    func([]string)
}

// lists are the five of the object ko and the settings s.
func lists(ko *svcapitypes.DataLakeSettings, s *svcsdktypes.DataLakeSettings) []list {
	spec, st := &ko.Spec, &ko.Status
	return []list{
		{"dataLakeAdmins", &spec.DataLakeAdmins, &st.OwnedDataLakeAdmins, &st.UnmanagedDataLakeAdmins,
			identifiers(s.DataLakeAdmins), func(v []string) { s.DataLakeAdmins = principals(v) }},
		{"readOnlyAdmins", &spec.ReadOnlyAdmins, &st.OwnedReadOnlyAdmins, &st.UnmanagedReadOnlyAdmins,
			identifiers(s.ReadOnlyAdmins), func(v []string) { s.ReadOnlyAdmins = principals(v) }},
		{"externalDataFilteringAllowList", &spec.ExternalDataFilteringAllowList, &st.OwnedExternalDataFilteringAllowList, &st.UnmanagedExternalDataFilteringAllowList,
			identifiers(s.ExternalDataFilteringAllowList), func(v []string) { s.ExternalDataFilteringAllowList = principals(v) }},
		{"trustedResourceOwners", &spec.TrustedResourceOwners, &st.OwnedTrustedResourceOwners, &st.UnmanagedTrustedResourceOwners,
			s.TrustedResourceOwners, func(v []string) { s.TrustedResourceOwners = v }},
		{"authorizedSessionTagValueList", &spec.AuthorizedSessionTagValueList, &st.OwnedAuthorizedSessionTagValueList, &st.UnmanagedAuthorizedSessionTagValueList,
			s.AuthorizedSessionTagValueList, func(v []string) { s.AuthorizedSessionTagValueList = v }},
	}
}

// setRead is the read: the settings as they are. A list holds only what the
// object lists or owns, so the comparison sees what to add and what to
// remove and never what someone else added; that goes to the unmanaged
// status list. takeOn is whether the entries it lists become its own.
func setRead(ko *svcapitypes.DataLakeSettings, s *svcsdktypes.DataLakeSettings, takeOn bool) {
	if s == nil {
		s = &svcsdktypes.DataLakeSettings{}
	}
	for _, l := range lists(ko, s) {
		p := planList(*l.spec, *l.owned, l.current)
		if takeOn {
			*l.owned = p.read
		} else {
			*l.owned = p.kept
		}
		*l.spec, *l.unmanaged = p.read, p.unmanaged
	}
	ko.Spec.AllowExternalDataFiltering = aws.Bool(aws.ToBool(s.AllowExternalDataFiltering))
	ko.Spec.AllowFullTableExternalDataAccess = aws.Bool(aws.ToBool(s.AllowFullTableExternalDataAccess))
	ko.Spec.UseOnlyIAMForNewDatabases = onlyIAM(s.CreateDatabaseDefaultPermissions)
	ko.Spec.UseOnlyIAMForNewTables = onlyIAM(s.CreateTableDefaultPermissions)
	ko.Spec.Parameters = nil
	if len(s.Parameters) > 0 {
		ko.Spec.Parameters = aws.StringMap(s.Parameters)
	}
}

// apply is the settings s with the object's on top, and each change that
// makes to s, for the log. What the object leaves out keeps its value. It
// leaves the owned and unmanaged status lists as they are once the result
// is written.
func apply(ko *svcapitypes.DataLakeSettings, s svcsdktypes.DataLakeSettings) (svcsdktypes.DataLakeSettings, []string) {
	var changes []string
	change := func(name string, from, to any) {
		changes = append(changes, fmt.Sprintf("%s: %v -> %v", name, from, to))
	}
	for _, l := range lists(ko, &s) {
		p := planList(*l.spec, *l.owned, l.current)
		if p.changed {
			change(l.name, l.current, p.write)
			l.set(p.write)
		}
		*l.owned, *l.unmanaged = p.synced, p.unmanaged
	}
	for _, b := range []struct {
		name string
		want *bool
		have **bool
	}{
		{"allowExternalDataFiltering", ko.Spec.AllowExternalDataFiltering, &s.AllowExternalDataFiltering},
		{"allowFullTableExternalDataAccess", ko.Spec.AllowFullTableExternalDataAccess, &s.AllowFullTableExternalDataAccess},
	} {
		if b.want != nil && *b.want != aws.ToBool(*b.have) {
			change(b.name, aws.ToBool(*b.have), *b.want)
			*b.have = aws.Bool(*b.want)
		}
	}
	for _, d := range []struct {
		name string
		want *bool
		have *[]svcsdktypes.PrincipalPermissions
	}{
		{"useOnlyIAMForNewDatabases", ko.Spec.UseOnlyIAMForNewDatabases, &s.CreateDatabaseDefaultPermissions},
		{"useOnlyIAMForNewTables", ko.Spec.UseOnlyIAMForNewTables, &s.CreateTableDefaultPermissions},
	} {
		if have := onlyIAM(*d.have); d.want != nil && !reflect.DeepEqual(d.want, have) {
			from := "neither"
			if have != nil {
				from = fmt.Sprint(*have)
			}
			change(d.name, from, *d.want)
			*d.have = defaultPermissions(*d.want)
		}
	}
	parameters := map[string]string{}
	for k, v := range s.Parameters {
		parameters[k] = v
	}
	for k, v := range ko.Spec.Parameters {
		if have, ok := parameters[k]; v != nil && (!ok || have != *v) {
			change("parameters."+k, fmt.Sprintf("%q", have), fmt.Sprintf("%q", *v))
			parameters[k] = *v
		}
	}
	if len(parameters) > 0 {
		s.Parameters = parameters
	}
	return s, changes
}

// customPreCompare compares what the object sets: a list as a set (the read
// has already left out what the object does not own), a parameter for each
// key listed, and nothing for a field left out.
func customPreCompare(delta *ackcompare.Delta, a *resource, b *resource) {
	want, have := a.ko.Spec, b.ko.Spec
	for _, l := range []struct {
		path       string
		want, have []*string
	}{
		{"Spec.DataLakeAdmins", want.DataLakeAdmins, have.DataLakeAdmins},
		{"Spec.ReadOnlyAdmins", want.ReadOnlyAdmins, have.ReadOnlyAdmins},
		{"Spec.ExternalDataFilteringAllowList", want.ExternalDataFilteringAllowList, have.ExternalDataFilteringAllowList},
		{"Spec.TrustedResourceOwners", want.TrustedResourceOwners, have.TrustedResourceOwners},
		{"Spec.AuthorizedSessionTagValueList", want.AuthorizedSessionTagValueList, have.AuthorizedSessionTagValueList},
	} {
		if !reflect.DeepEqual(toSet(l.want), toSet(l.have)) {
			// Never nil: an observed object's drift leaves out a field that
			// is not set (reconcilepolicy.Drift), and a list no longer set
			// is entries to remove.
			delta.Add(l.path, append([]*string{}, l.want...), l.have)
		}
	}
	for _, f := range []struct {
		path       string
		want, have *bool
	}{
		{"Spec.AllowExternalDataFiltering", want.AllowExternalDataFiltering, have.AllowExternalDataFiltering},
		{"Spec.AllowFullTableExternalDataAccess", want.AllowFullTableExternalDataAccess, have.AllowFullTableExternalDataAccess},
		{"Spec.UseOnlyIAMForNewDatabases", want.UseOnlyIAMForNewDatabases, have.UseOnlyIAMForNewDatabases},
		{"Spec.UseOnlyIAMForNewTables", want.UseOnlyIAMForNewTables, have.UseOnlyIAMForNewTables},
	} {
		if f.want != nil && !reflect.DeepEqual(f.want, f.have) {
			delta.Add(f.path, f.want, f.have)
		}
	}
	for k, v := range want.Parameters {
		if got, ok := have.Parameters[k]; v != nil && (!ok || aws.ToString(got) != *v) {
			delta.Add("Spec.Parameters", want.Parameters, have.Parameters)
			break
		}
	}
}

// plan is what one additive list needs, from the spec's entries (listed),
// the entries the object owns (status) and the setting's (current).
type plan struct {
	// write is the setting with what is listed added and what is owned and
	// no longer listed removed; changed is whether it differs.
	write   []string
	changed bool
	// read is the listed and owned entries that are there: the spec's list
	// as read, and the owned one where the object takes on what it lists.
	// kept is the owned entries alone that are there. synced is the owned
	// list once write is written: the listed entries.
	read, kept, synced []*string
	// unmanaged is there, not listed and not owned: kept, and reported for
	// import.
	unmanaged []*string
}

// planList is the additive rule for one list. Listing an entry that is
// already there takes it on, so taking it off the list later removes it.
// Unlike Organization's, an emptied list removes what the object owns too:
// an administrator taken off the list must not stay one because they were
// the last.
func planList(listed, owned []*string, current []string) plan {
	l, o, c := toSet(listed), toSet(owned), map[string]bool{}
	var p plan
	for _, s := range current {
		c[s] = true
		if o[s] && !l[s] {
			p.changed = true
			continue
		}
		p.write = append(p.write, s)
	}
	for _, s := range sorted(l, func(s string) bool { return !c[s] }) {
		p.write = append(p.write, *s)
		p.changed = true
	}
	p.read = sorted(c, func(s string) bool { return l[s] || o[s] })
	p.kept = sorted(c, func(s string) bool { return o[s] })
	p.synced = sorted(l, nil)
	p.unmanaged = sorted(c, func(s string) bool { return !l[s] && !o[s] })
	return p
}

func toSet(ss []*string) map[string]bool {
	m := map[string]bool{}
	for _, s := range ss {
		if s != nil {
			m[*s] = true
		}
	}
	return m
}

// sorted is the set's members that keep accepts (all of them for nil),
// sorted; nil when there are none, so an empty status list is left out.
func sorted(set map[string]bool, keep func(string) bool) []*string {
	var out []string
	for s := range set {
		if keep == nil || keep(s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sort.Strings(out)
	return aws.StringSlice(out)
}

func identifiers(ps []svcsdktypes.DataLakePrincipal) []string {
	var out []string
	for _, p := range ps {
		if p.DataLakePrincipalIdentifier != nil {
			out = append(out, *p.DataLakePrincipalIdentifier)
		}
	}
	return out
}

func principals(ids []string) []svcsdktypes.DataLakePrincipal {
	out := []svcsdktypes.DataLakePrincipal{}
	for _, id := range ids {
		out = append(out, svcsdktypes.DataLakePrincipal{DataLakePrincipalIdentifier: aws.String(id)})
	}
	return out
}

// onlyIAM is a default permission as a boolean: true for ALL to
// IAM_ALLOWED_PRINCIPALS, false for none, and nil for anything else, which
// Lake Formation does not take and either value replaces.
func onlyIAM(ps []svcsdktypes.PrincipalPermissions) *bool {
	switch {
	case len(ps) == 0:
		return aws.Bool(false)
	case len(ps) == 1 && ps[0].Principal != nil &&
		aws.ToString(ps[0].Principal.DataLakePrincipalIdentifier) == iamAllowedPrincipals &&
		len(ps[0].Permissions) == 1 && ps[0].Permissions[0] == svcsdktypes.PermissionAll:
		return aws.Bool(true)
	}
	return nil
}

// defaultPermissions is onlyIAM's inverse.
func defaultPermissions(onlyIAM bool) []svcsdktypes.PrincipalPermissions {
	if !onlyIAM {
		return []svcsdktypes.PrincipalPermissions{}
	}
	return []svcsdktypes.PrincipalPermissions{{
		Principal:   &svcsdktypes.DataLakePrincipal{DataLakePrincipalIdentifier: aws.String(iamAllowedPrincipals)},
		Permissions: []svcsdktypes.Permission{svcsdktypes.PermissionAll},
	}}
}

// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package data_lake_settings

import (
	"reflect"
	"testing"

	ackcompare "github.com/aws-controllers-k8s/runtime/pkg/compare"
	"github.com/aws/aws-sdk-go-v2/aws"
	svcsdktypes "github.com/aws/aws-sdk-go-v2/service/lakeformation/types"

	svcapitypes "github.com/highfivelabs/ack-extensions/services/lakeformation/apis/v1alpha1"
)

// existing is an account in use: every setting has something in it.
func existing() svcsdktypes.DataLakeSettings {
	return svcsdktypes.DataLakeSettings{
		DataLakeAdmins:                   principals([]string{"zoe", "ann"}),
		ReadOnlyAdmins:                   principals([]string{"auditor"}),
		ExternalDataFilteringAllowList:   principals([]string{"111122223333"}),
		TrustedResourceOwners:            []string{"444455556666"},
		AuthorizedSessionTagValueList:    []string{"engine"},
		AllowExternalDataFiltering:       aws.Bool(true),
		AllowFullTableExternalDataAccess: aws.Bool(true),
		CreateDatabaseDefaultPermissions: defaultPermissions(true),
		CreateTableDefaultPermissions:    defaultPermissions(true),
		Parameters:                       map[string]string{"CROSS_ACCOUNT_VERSION": "4", "SET_SOURCE_IDENTITY": "TRUE"},
	}
}

func ss(v ...string) []*string {
	if len(v) == 0 {
		return nil
	}
	return aws.StringSlice(v)
}

// An object that sets nothing changes nothing, and what it leaves out
// survives a write of something else.
func TestApplyKeepsWhatTheObjectLeavesOut(t *testing.T) {
	got, changed := apply(&svcapitypes.DataLakeSettings{}, existing())
	if changed || !reflect.DeepEqual(got, existing()) {
		t.Fatalf("an empty spec changed the settings (%v): %+v", changed, got)
	}

	ko := &svcapitypes.DataLakeSettings{}
	ko.Spec.DataLakeAdmins = ss("bob")
	ko.Spec.Parameters = map[string]*string{"CROSS_ACCOUNT_VERSION": aws.String("5")}
	want := existing()
	want.DataLakeAdmins = principals([]string{"zoe", "ann", "bob"})
	want.Parameters["CROSS_ACCOUNT_VERSION"] = "5"
	got, changed = apply(ko, existing())
	if !changed || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if !reflect.DeepEqual(ko.Status.OwnedDataLakeAdmins, ss("bob")) || !reflect.DeepEqual(ko.Status.UnmanagedDataLakeAdmins, ss("ann", "zoe")) {
		t.Fatalf("status: owned %v, unmanaged %v", aws.ToStringSlice(ko.Status.OwnedDataLakeAdmins), aws.ToStringSlice(ko.Status.UnmanagedDataLakeAdmins))
	}
	if _, again := apply(ko, got); again {
		t.Fatal("applying the same object twice changes the settings twice")
	}
}

func TestApplyBooleans(t *testing.T) {
	ko := &svcapitypes.DataLakeSettings{}
	ko.Spec.AllowExternalDataFiltering = aws.Bool(false)
	ko.Spec.UseOnlyIAMForNewDatabases = aws.Bool(false)
	got, changed := apply(ko, existing())
	want := existing()
	want.AllowExternalDataFiltering = aws.Bool(false)
	want.CreateDatabaseDefaultPermissions = []svcsdktypes.PrincipalPermissions{}
	if !changed || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	// False is what an unset one is in Lake Formation.
	if _, changed = apply(ko, svcsdktypes.DataLakeSettings{}); changed {
		t.Fatal("false over unset is a change")
	}
	ko.Spec.UseOnlyIAMForNewDatabases = aws.Bool(true)
	got, _ = apply(ko, svcsdktypes.DataLakeSettings{})
	if v := onlyIAM(got.CreateDatabaseDefaultPermissions); v == nil || !*v || got.CreateTableDefaultPermissions != nil {
		t.Fatalf("got %+v", got)
	}
}

func TestOnlyIAM(t *testing.T) {
	other := defaultPermissions(true)
	other[0].Principal.DataLakePrincipalIdentifier = aws.String("ann")
	narrower := defaultPermissions(true)
	narrower[0].Permissions = []svcsdktypes.Permission{svcsdktypes.PermissionSelect}
	for name, ps := range map[string][]svcsdktypes.PrincipalPermissions{
		"another principal": other, "another permission": narrower, "two": append(defaultPermissions(true), other...), "no principal": {{}},
	} {
		if v := onlyIAM(ps); v != nil {
			t.Errorf("%s: %v, want neither", name, *v)
		}
	}
	// Either value replaces what is neither.
	for _, want := range []bool{true, false} {
		ko := &svcapitypes.DataLakeSettings{}
		ko.Spec.UseOnlyIAMForNewTables = aws.Bool(want)
		got, changed := apply(ko, svcsdktypes.DataLakeSettings{CreateTableDefaultPermissions: other})
		if v := onlyIAM(got.CreateTableDefaultPermissions); !changed || v == nil || *v != want {
			t.Errorf("want %v, got %+v", want, got.CreateTableDefaultPermissions)
		}
	}
}

func TestPlanList(t *testing.T) {
	for name, c := range map[string]struct {
		listed, owned   []string
		current         []string
		write           []string
		changed         bool
		read, unmanaged []string
	}{
		"nothing listed or owned": {nil, nil, []string{"b", "a"}, []string{"b", "a"}, false, nil, []string{"a", "b"}},
		"add":                     {[]string{"c"}, nil, []string{"b"}, []string{"b", "c"}, true, nil, []string{"b"}},
		"take on what is there":   {[]string{"a"}, nil, []string{"b", "a"}, []string{"b", "a"}, false, []string{"a"}, []string{"b"}},
		"put back":                {[]string{"a"}, []string{"a"}, []string{"b"}, []string{"b", "a"}, true, nil, []string{"b"}},
		"remove what is owned":    {[]string{"a"}, []string{"a", "c"}, []string{"a", "b", "c"}, []string{"a", "b"}, true, []string{"a", "c"}, []string{"b"}},
		"remove the last":         {nil, []string{"a"}, []string{"a", "b"}, []string{"b"}, true, []string{"a"}, []string{"b"}},
		"the last of all":         {nil, []string{"a"}, []string{"a"}, nil, true, []string{"a"}, nil},
		"owned and already gone":  {nil, []string{"a"}, []string{"b"}, []string{"b"}, false, nil, []string{"b"}},
	} {
		t.Run(name, func(t *testing.T) {
			p := planList(ss(c.listed...), ss(c.owned...), c.current)
			if !reflect.DeepEqual(p.write, c.write) || p.changed != c.changed {
				t.Errorf("write %v (changed %v), want %v (%v)", p.write, p.changed, c.write, c.changed)
			}
			if !reflect.DeepEqual(p.read, ss(c.read...)) || !reflect.DeepEqual(p.unmanaged, ss(c.unmanaged...)) || !reflect.DeepEqual(p.synced, ss(c.listed...)) {
				t.Errorf("read %v, unmanaged %v, synced %v", aws.ToStringSlice(p.read), aws.ToStringSlice(p.unmanaged), aws.ToStringSlice(p.synced))
			}
		})
	}
}

// The comparison sees a difference exactly when a write would change
// something, or the two would loop or miss a change.
func TestCompareAgreesWithApply(t *testing.T) {
	specs := map[string]struct {
		change func(*svcapitypes.DataLakeSettings)
		differ bool
	}{
		"nothing set":            {func(*svcapitypes.DataLakeSettings) {}, false},
		"an admin there":         {func(ko *svcapitypes.DataLakeSettings) { ko.Spec.DataLakeAdmins = ss("ann") }, false},
		"an admin missing":       {func(ko *svcapitypes.DataLakeSettings) { ko.Spec.DataLakeAdmins = ss("ann", "bob") }, true},
		"the last owned one off": {func(ko *svcapitypes.DataLakeSettings) { ko.Status.OwnedReadOnlyAdmins = ss("auditor") }, true},
		"an owner missing":       {func(ko *svcapitypes.DataLakeSettings) { ko.Spec.TrustedResourceOwners = ss("1") }, true},
		"a tag value missing":    {func(ko *svcapitypes.DataLakeSettings) { ko.Spec.AuthorizedSessionTagValueList = ss("x") }, true},
		"an account missing":     {func(ko *svcapitypes.DataLakeSettings) { ko.Spec.ExternalDataFilteringAllowList = ss("1") }, true},
		"a parameter as it is": {func(ko *svcapitypes.DataLakeSettings) {
			ko.Spec.Parameters = map[string]*string{"CROSS_ACCOUNT_VERSION": aws.String("4")}
		}, false},
		"a parameter that differs": {func(ko *svcapitypes.DataLakeSettings) {
			ko.Spec.Parameters = map[string]*string{"CROSS_ACCOUNT_VERSION": aws.String("3")}
		}, true},
		"filtering as it is":    {func(ko *svcapitypes.DataLakeSettings) { ko.Spec.AllowExternalDataFiltering = aws.Bool(true) }, false},
		"filtering off":         {func(ko *svcapitypes.DataLakeSettings) { ko.Spec.AllowExternalDataFiltering = aws.Bool(false) }, true},
		"full access off":       {func(ko *svcapitypes.DataLakeSettings) { ko.Spec.AllowFullTableExternalDataAccess = aws.Bool(false) }, true},
		"databases as they are": {func(ko *svcapitypes.DataLakeSettings) { ko.Spec.UseOnlyIAMForNewDatabases = aws.Bool(true) }, false},
		"databases off":         {func(ko *svcapitypes.DataLakeSettings) { ko.Spec.UseOnlyIAMForNewDatabases = aws.Bool(false) }, true},
		"tables off":            {func(ko *svcapitypes.DataLakeSettings) { ko.Spec.UseOnlyIAMForNewTables = aws.Bool(false) }, true},
	}
	for name, c := range specs {
		t.Run(name, func(t *testing.T) {
			desired := &svcapitypes.DataLakeSettings{}
			c.change(desired)
			s, latest := existing(), desired.DeepCopy()
			setRead(latest, &s)
			delta := ackcompare.NewDelta()
			customPreCompare(delta, &resource{desired}, &resource{latest})
			if differ := len(delta.Differences) > 0; differ != c.differ {
				t.Errorf("the comparison says %v, want %v", differ, c.differ)
			}
			// As customUpdate does: the read's status under the spec.
			ko := desired.DeepCopy()
			ko.Status = latest.Status
			if _, changed := apply(ko, existing()); changed != c.differ {
				t.Errorf("a write changes something: %v, want %v", changed, c.differ)
			}
		})
	}
}

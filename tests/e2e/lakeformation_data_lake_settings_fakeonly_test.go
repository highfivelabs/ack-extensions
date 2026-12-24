// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lakeformation"
	lftypes "github.com/aws/aws-sdk-go-v2/service/lakeformation/types"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/highfivelabs/ack-extensions/pkg/test/harness"
	lfv1 "github.com/highfivelabs/ack-extensions/services/lakeformation/apis/v1alpha1"
)

// DataLakeSettings: an account's Lake Formation settings, Terraform's
// aws_lakeformation_data_lake_settings. The account here is in use before
// the object: what the object leaves out must survive all of it.
//
// Not run live: the settings are the account's own, and an administrator
// left behind by a broken run would keep every right over its data lake.
func TestDataLakeSettings(t *testing.T) {
	if harness.IsLive() {
		t.Skip("the settings are the whole account's and cannot be deleted")
	}
	scheme := runtime.NewScheme()
	_ = lfv1.AddToScheme(scheme)
	env := harness.Start(t, "lakeformation", scheme)
	cloud := lakeformation.NewFromConfig(env.AWS)
	ctx := context.Background()
	installRetainOnly(t, ctx, env.Client)

	role := func(name string) string { return "arn:aws:iam::" + env.Account + ":role/" + name }
	principals := func(names ...string) []lftypes.DataLakePrincipal {
		out := []lftypes.DataLakePrincipal{}
		for _, n := range names {
			out = append(out, lftypes.DataLakePrincipal{DataLakePrincipalIdentifier: aws.String(role(n))})
		}
		return out
	}
	read := func() *lftypes.DataLakeSettings {
		t.Helper()
		out, err := cloud.GetDataLakeSettings(ctx, &lakeformation.GetDataLakeSettingsInput{})
		if err != nil {
			t.Fatal(err)
		}
		return out.DataLakeSettings
	}
	put := func(s *lftypes.DataLakeSettings) {
		t.Helper()
		if _, err := cloud.PutDataLakeSettings(ctx, &lakeformation.PutDataLakeSettingsInput{DataLakeSettings: s}); err != nil {
			t.Fatal(err)
		}
	}
	names := func(ps []lftypes.DataLakePrincipal) string {
		var out []string
		for _, p := range ps {
			out = append(out, strings.TrimPrefix(aws.ToString(p.DataLakePrincipalIdentifier), role("")))
		}
		sort.Strings(out)
		return strings.Join(out, ",")
	}
	adminsAre := func(t *testing.T, want string) {
		t.Helper()
		harness.Eventually(t, 60*time.Second, "administrators "+want, func() error {
			if got := names(read().DataLakeAdmins); got != want {
				return fmt.Errorf("the administrators are %q", got)
			}
			return nil
		})
	}
	get := func(t *testing.T, o *lfv1.DataLakeSettings) *lfv1.DataLakeSettings {
		t.Helper()
		got := &lfv1.DataLakeSettings{}
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(o), got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	waitSynced := func(t *testing.T, o *lfv1.DataLakeSettings) {
		t.Helper()
		harness.Eventually(t, 60*time.Second, o.Name+" synced", func() error {
			got := &lfv1.DataLakeSettings{}
			if err := env.Client.Get(ctx, client.ObjectKeyFromObject(o), got); err != nil {
				return err
			}
			if ok, why := synced(got.Status.Conditions); !ok {
				return fmt.Errorf("not synced: %s", why)
			}
			return nil
		})
	}
	update := func(t *testing.T, o *lfv1.DataLakeSettings, change func(*lfv1.DataLakeSettings)) {
		t.Helper()
		harness.Eventually(t, 30*time.Second, o.Name+" updated", func() error {
			got := &lfv1.DataLakeSettings{}
			if err := env.Client.Get(ctx, client.ObjectKeyFromObject(o), got); err != nil {
				return err
			}
			change(got)
			return env.Client.Update(ctx, got)
		})
	}
	updates := func(name string) int {
		n := 0
		for _, line := range strings.Split(env.Logs(), "\n") {
			if strings.Contains(line, ">>> rm.sdkUpdate") && strings.Contains(line, fmt.Sprintf("%q", name)) {
				n++
			}
		}
		return n
	}

	// The account in use: every setting has something in it.
	onlyIAM := []lftypes.PrincipalPermissions{{
		Principal:   &lftypes.DataLakePrincipal{DataLakePrincipalIdentifier: aws.String("IAM_ALLOWED_PRINCIPALS")},
		Permissions: []lftypes.Permission{lftypes.PermissionAll},
	}}
	put(&lftypes.DataLakeSettings{
		DataLakeAdmins:                   principals("console-admin"),
		ReadOnlyAdmins:                   principals("auditor"),
		ExternalDataFilteringAllowList:   []lftypes.DataLakePrincipal{{DataLakePrincipalIdentifier: aws.String("111122223333")}},
		TrustedResourceOwners:            []string{"444455556666"},
		AuthorizedSessionTagValueList:    []string{"engine"},
		AllowExternalDataFiltering:       aws.Bool(true),
		AllowFullTableExternalDataAccess: aws.Bool(true),
		CreateDatabaseDefaultPermissions: onlyIAM,
		CreateTableDefaultPermissions:    onlyIAM,
		Parameters:                       map[string]string{"CROSS_ACCOUNT_VERSION": "4", "SET_SOURCE_IDENTITY": "TRUE"},
	})
	// leftAlone is that all but the administrators, the default for new
	// databases and the cross-account version is as it was put.
	leftAlone := func(t *testing.T) {
		t.Helper()
		s := read()
		if names(s.ReadOnlyAdmins) != "auditor" || len(s.ExternalDataFilteringAllowList) != 1 ||
			!reflect.DeepEqual(s.TrustedResourceOwners, []string{"444455556666"}) ||
			!reflect.DeepEqual(s.AuthorizedSessionTagValueList, []string{"engine"}) ||
			!aws.ToBool(s.AllowExternalDataFiltering) || !aws.ToBool(s.AllowFullTableExternalDataAccess) ||
			len(s.CreateTableDefaultPermissions) != 1 || s.Parameters["SET_SOURCE_IDENTITY"] != "TRUE" {
			t.Fatalf("a setting the object leaves out changed: %+v", s)
		}
	}

	object := func(name string, annotations map[string]string, admins ...string) *lfv1.DataLakeSettings {
		o := &lfv1.DataLakeSettings{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Annotations: annotations}}
		for _, a := range admins {
			o.Spec.DataLakeAdmins = append(o.Spec.DataLakeAdmins, aws.String(role(a)))
		}
		return o
	}
	retain := map[string]string{ackv1alpha1.AnnotationDeletionPolicy: string(ackv1alpha1.DeletionPolicyRetain)}

	t.Run("an object that does not say it is retained is refused", func(t *testing.T) {
		harness.Eventually(t, 60*time.Second, "the retain-only policy's refusal", func() error {
			err := env.Client.Create(ctx, object("bare", nil, "platform"), client.DryRunAll)
			if err == nil {
				return errors.New("it was accepted")
			}
			if !strings.Contains(err.Error(), "deletion-policy: retain") {
				return fmt.Errorf("refused for another reason: %w", err)
			}
			return nil
		})
	})

	settings := object("account", retain, "platform", "data")
	settings.Spec.UseOnlyIAMForNewDatabases = aws.Bool(false)
	settings.Spec.Parameters = map[string]*string{"CROSS_ACCOUNT_VERSION": aws.String("5")}

	t.Run("create adds to the settings and keeps the rest", func(t *testing.T) {
		if err := env.Client.Create(ctx, settings); err != nil {
			t.Fatal(err)
		}
		waitSynced(t, settings)
		adminsAre(t, "console-admin,data,platform")
		leftAlone(t)
		if s := read(); len(s.CreateDatabaseDefaultPermissions) != 0 || s.Parameters["CROSS_ACCOUNT_VERSION"] != "5" {
			t.Fatalf("not put: %+v", s)
		}
		got := get(t, settings)
		if len(got.Spec.DataLakeAdmins) != 2 || got.Spec.UseOnlyIAMForNewTables != nil || got.Spec.ReadOnlyAdmins != nil {
			t.Fatalf("the create changed the spec: %+v", got.Spec)
		}
		if un := aws.ToStringSlice(got.Status.UnmanagedDataLakeAdmins); !reflect.DeepEqual(un, []string{role("console-admin")}) {
			t.Fatalf("unmanaged administrators %v", un)
		}
		before := updates(settings.Name)
		time.Sleep(15 * time.Second)
		if n := updates(settings.Name); n != before {
			t.Fatalf("updated %d times across resyncs", n-before)
		}
	})

	t.Run("a removed administrator is put back, another's is kept", func(t *testing.T) {
		s := read()
		s.DataLakeAdmins = principals("console-admin", "platform", "second-console-admin")
		put(s)
		adminsAre(t, "console-admin,data,platform,second-console-admin")
		leftAlone(t)
	})

	t.Run("an administrator taken off the list is removed", func(t *testing.T) {
		update(t, settings, func(o *lfv1.DataLakeSettings) { o.Spec.DataLakeAdmins = aws.StringSlice([]string{role("platform")}) })
		adminsAre(t, "console-admin,platform,second-console-admin")
	})

	t.Run("so is the last one", func(t *testing.T) {
		update(t, settings, func(o *lfv1.DataLakeSettings) { o.Spec.DataLakeAdmins = nil })
		adminsAre(t, "console-admin,second-console-admin")
		leftAlone(t)
	})

	t.Run("deleting the object leaves the settings", func(t *testing.T) {
		update(t, settings, func(o *lfv1.DataLakeSettings) { o.Spec.DataLakeAdmins = aws.StringSlice([]string{role("platform")}) })
		adminsAre(t, "console-admin,platform,second-console-admin")
		if err := env.Client.Delete(ctx, settings); err != nil {
			t.Fatal(err)
		}
		harness.Eventually(t, 60*time.Second, "the object gone", func() error {
			err := env.Client.Get(ctx, client.ObjectKeyFromObject(settings), &lfv1.DataLakeSettings{})
			if err == nil {
				return fmt.Errorf("object still present")
			}
			return client.IgnoreNotFound(err)
		})
		adminsAre(t, "console-admin,platform,second-console-admin")
		leftAlone(t)
	})

	t.Run("an object that only observes changes nothing", func(t *testing.T) {
		watch := object("watch", map[string]string{
			ackv1alpha1.AnnotationDeletionPolicy: string(ackv1alpha1.DeletionPolicyRetain),
			"krm.hfl.dev/reconcile-policy":       "observe",
		}, "never", "console-admin")
		if err := env.Client.Create(ctx, watch); err != nil {
			t.Fatal(err)
		}
		harness.Eventually(t, 60*time.Second, "the administrators reported", func() error {
			if got := get(t, watch); len(got.Status.UnmanagedDataLakeAdmins) != 2 {
				return fmt.Errorf("unmanaged administrators %v", aws.ToStringSlice(got.Status.UnmanagedDataLakeAdmins))
			}
			return nil
		})
		adminsAre(t, "console-admin,platform,second-console-admin")

		// It listed another's administrator. Taken off the list while it
		// only observes, and then managed, it leaves them there.
		update(t, watch, func(o *lfv1.DataLakeSettings) { o.Spec.DataLakeAdmins = nil })
		harness.Eventually(t, 60*time.Second, "all three reported", func() error {
			if got := get(t, watch); len(got.Status.UnmanagedDataLakeAdmins) != 3 || got.Status.OwnedDataLakeAdmins != nil {
				return fmt.Errorf("unmanaged %v, owned %v", aws.ToStringSlice(got.Status.UnmanagedDataLakeAdmins), aws.ToStringSlice(got.Status.OwnedDataLakeAdmins))
			}
			return nil
		})
		// ACK's runtime sees an annotation change with the next spec edit;
		// this one asks for what the account has.
		update(t, watch, func(o *lfv1.DataLakeSettings) {
			delete(o.Annotations, "krm.hfl.dev/reconcile-policy")
			o.Spec.UseOnlyIAMForNewTables = aws.Bool(true)
		})
		harness.Eventually(t, 60*time.Second, "the object managed", func() error {
			if got := get(t, watch); len(got.Finalizers) == 0 {
				return fmt.Errorf("no finalizer yet")
			}
			return nil
		})
		waitSynced(t, watch)
		adminsAre(t, "console-admin,platform,second-console-admin")
	})
}

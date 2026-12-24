// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"context"
	"fmt"
	"testing"
	"time"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/redshift"
	redshifttypes "github.com/aws/aws-sdk-go-v2/service/redshift/types"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/highfivelabs/ack-extensions/pkg/test/harness"
	rsv1 "github.com/highfivelabs/ack-extensions/services/redshift/apis/v1alpha1"
)

// TestRedshift covers ClusterSubnetGroup, ClusterParameterGroup and Cluster,
// generated from redshift-controller main: create with references between
// them, and delete. moto has no ModifyClusterSubnetGroup,
// ModifyClusterParameterGroup or ModifyClusterIamRoles, so parameter
// overrides, subnet changes and role changes are not proven.
func TestRedshift(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = rsv1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)
	env := harness.Start(t, "redshift", scheme)
	cloud := redshift.NewFromConfig(env.AWS)
	network := ec2.NewFromConfig(env.AWS)
	ctx := context.Background()

	vpc, err := network.CreateVpc(ctx, &ec2.CreateVpcInput{CidrBlock: aws.String("10.0.0.0/16")})
	if err != nil {
		t.Fatal(err)
	}
	subnet, err := network.CreateSubnet(ctx, &ec2.CreateSubnetInput{VpcId: vpc.Vpc.VpcId, CidrBlock: aws.String("10.0.1.0/24")})
	if err != nil {
		t.Fatal(err)
	}
	password := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "warehouse-admin", Namespace: "default"},
		StringData: map[string]string{"password": "Password-For-A-Test-1"},
	}
	if err := env.Client.Create(ctx, password); err != nil {
		t.Fatal(err)
	}

	group := &rsv1.ClusterSubnetGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "warehouse", Namespace: "default"},
		Spec: rsv1.ClusterSubnetGroupSpec{
			Name:        aws.String("ackx-warehouse"),
			Description: aws.String("warehouse subnets"),
			SubnetIDs:   []*string{subnet.Subnet.SubnetId},
			Tags:        []*rsv1.Tag{{Key: aws.String("team"), Value: aws.String("data")}},
		},
	}
	params := &rsv1.ClusterParameterGroup{
		ObjectMeta: metav1.ObjectMeta{Name: "warehouse", Namespace: "default"},
		Spec: rsv1.ClusterParameterGroupSpec{
			Name:        aws.String("ackx-warehouse"),
			Family:      aws.String("redshift-2.0"),
			Description: aws.String("warehouse parameters"),
		},
	}
	ref := func(name string) *ackv1alpha1.AWSResourceReferenceWrapper {
		return &ackv1alpha1.AWSResourceReferenceWrapper{From: &ackv1alpha1.AWSResourceReference{Name: aws.String(name)}}
	}
	auth := &ackv1alpha1.SecretKeyReference{Key: "password"}
	auth.Name, auth.Namespace = "warehouse-admin", "default"
	cluster := &rsv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "warehouse", Namespace: "default",
			Annotations: map[string]string{"redshift.services.k8s.aws/skip-final-snapshot": "true"},
		},
		Spec: rsv1.ClusterSpec{
			Identifier:               aws.String("ackx-warehouse"),
			NodeType:                 aws.String("ra3.large"),
			Type:                     aws.String("single-node"),
			MasterUsername:           aws.String("warehouseadmin"),
			MasterUserPassword:       auth,
			ClusterSubnetGroupRef:    ref("warehouse"),
			ClusterParameterGroupRef: ref("warehouse"),
			Tags:                     []*rsv1.Tag{{Key: aws.String("team"), Value: aws.String("data")}},
		},
	}
	for _, o := range []client.Object{group, params, cluster} {
		if err := env.Client.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	cleanupLog(t, "redshift cluster", func() error {
		_, err := cloud.DeleteCluster(ctx, &redshift.DeleteClusterInput{ClusterIdentifier: cluster.Spec.Identifier, SkipFinalClusterSnapshot: aws.Bool(true)})
		return err
	})

	t.Run("the groups are made and synced", func(t *testing.T) {
		harness.Eventually(t, 60*time.Second, "subnet group synced", func() error {
			got := &rsv1.ClusterSubnetGroup{}
			if err := env.Client.Get(ctx, client.ObjectKeyFromObject(group), got); err != nil {
				return err
			}
			if ok, why := synced(got.Status.Conditions); !ok {
				return fmt.Errorf("not synced: %s", why)
			}
			return nil
		})
		out, err := cloud.DescribeClusterSubnetGroups(ctx, &redshift.DescribeClusterSubnetGroupsInput{ClusterSubnetGroupName: group.Spec.Name})
		if err != nil || len(out.ClusterSubnetGroups) != 1 || len(out.ClusterSubnetGroups[0].Subnets) != 1 {
			t.Fatalf("cloud subnet group %+v: %v", out, err)
		}
		harness.Eventually(t, 60*time.Second, "parameter group synced", func() error {
			got := &rsv1.ClusterParameterGroup{}
			if err := env.Client.Get(ctx, client.ObjectKeyFromObject(params), got); err != nil {
				return err
			}
			if ok, why := synced(got.Status.Conditions); !ok {
				return fmt.Errorf("not synced: %s", why)
			}
			return nil
		})
	})

	cloudCluster := func() (*redshifttypes.Cluster, error) {
		out, err := cloud.DescribeClusters(ctx, &redshift.DescribeClustersInput{ClusterIdentifier: cluster.Spec.Identifier})
		if err != nil {
			return nil, err
		}
		return &out.Clusters[0], nil
	}

	t.Run("the cluster is made in the referenced groups", func(t *testing.T) {
		harness.Eventually(t, 90*time.Second, "cluster synced", func() error {
			got := &rsv1.Cluster{}
			if err := env.Client.Get(ctx, client.ObjectKeyFromObject(cluster), got); err != nil {
				return err
			}
			if ok, why := synced(got.Status.Conditions); !ok {
				return fmt.Errorf("not synced: %s", why)
			}
			return nil
		})
		c, err := cloudCluster()
		if err != nil {
			t.Fatal(err)
		}
		if aws.ToString(c.ClusterSubnetGroupName) != "ackx-warehouse" ||
			len(c.ClusterParameterGroups) != 1 || aws.ToString(c.ClusterParameterGroups[0].ParameterGroupName) != "ackx-warehouse" {
			t.Fatalf("cloud cluster subnet group %q parameter groups %+v", aws.ToString(c.ClusterSubnetGroupName), c.ClusterParameterGroups)
		}
	})

	t.Run("delete deletes the cluster and the groups", func(t *testing.T) {
		if err := env.Client.Delete(ctx, cluster); err != nil {
			t.Fatal(err)
		}
		harness.Eventually(t, 90*time.Second, "cluster gone", func() error {
			if c, err := cloudCluster(); err == nil {
				return fmt.Errorf("cluster still %s", aws.ToString(c.ClusterStatus))
			}
			return nil
		})
		for _, o := range []client.Object{group, params} {
			if err := env.Client.Delete(ctx, o); err != nil {
				t.Fatal(err)
			}
		}
		harness.Eventually(t, 60*time.Second, "groups gone", func() error {
			if _, err := cloud.DescribeClusterSubnetGroups(ctx, &redshift.DescribeClusterSubnetGroupsInput{ClusterSubnetGroupName: group.Spec.Name}); err == nil {
				return fmt.Errorf("subnet group still there")
			}
			out, err := cloud.DescribeClusterParameterGroups(ctx, &redshift.DescribeClusterParameterGroupsInput{ParameterGroupName: params.Spec.Name})
			if err == nil && len(out.ParameterGroups) > 0 {
				return fmt.Errorf("parameter group still there")
			}
			return nil
		})
	})
}

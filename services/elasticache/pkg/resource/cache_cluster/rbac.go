// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package cache_cluster

// The elasticache kinds reference ACK's own elasticache kinds through
// pkg/ackmirrors (hack/generate.sh points them there); ACK's generator writes
// no RBAC marker for a reference to a kind of the same service.

// +kubebuilder:rbac:groups=elasticache.services.k8s.aws,resources=cacheparametergroups;cachesubnetgroups;snapshots;usergroups,verbs=get;list
// +kubebuilder:rbac:groups=elasticache.services.k8s.aws,resources=cacheparametergroups/status;cachesubnetgroups/status;snapshots/status;usergroups/status,verbs=get;list

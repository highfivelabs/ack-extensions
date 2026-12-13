#!/usr/bin/env bash
# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
#
# What ACK's own controllers (rds, ec2, s3, at the pins in go.mod and
# upstream.yaml) do when a spec field AWS treats as immutable changes, on
# kind against the fake AWS (moto). Nothing of ours is installed and nothing
# reaches real AWS.
#
# For each case: create, change the field, record the admission answer,
# conditions, events, controller log lines and moto's state; revert, and
# record again. docs/immutable-fields.md says what the results mean and what
# moto cannot show.
#
#   tests/immutable/run.sh          create the cluster, run, delete it
#   KEEP=1 tests/immutable/run.sh   leave the cluster up
#   ONLY=S3 ...                     run only the cases whose label holds it
#   REFS_ONLY=1 ...                 skip the immutable-field cases
#
# Needs docker, kind, kubectl, helm, crane, go, git and hack/moto.sh.
set -o errexit -o nounset -o pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT}"
export GOTOOLCHAIN=local
CLUSTER="${CLUSTER:-ack-immutable}"
NODE_IMAGE="${NODE_IMAGE:-kindest/node:v1.37.0}"
KEEP="${KEEP:-0}"
SETTLE="${SETTLE:-45}"
NS=ack-system
PY="${ROOT}/.cache/moto-venv/bin/python"
arch="$(go env GOARCH)"
[[ -x "${PY}" ]] || hack/moto.sh

DOCKER_CONFIG="$(mktemp -d)"
echo '{}' >"${DOCKER_CONFIG}/config.json"
export DOCKER_CONFIG
work="$(mktemp -d)"
export KUBECONFIG="${work}/kubeconfig"
pf_pid=""
cleanup() {
  # Each step may fail (a port-forward already gone); the rest still run.
  [[ -n "${pf_pid}" ]] && kill "${pf_pid}" 2>/dev/null || true
  [[ "${KEEP}" == 1 ]] || kind delete cluster --name "${CLUSTER}" >/dev/null 2>&1 || true
  rm -rf "${work}" "${DOCKER_CONFIG}"
}
trap cleanup EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }
ok() { echo "ok: $*"; }
failed=0
# expect <what> <actual> <bash pattern>: record a mismatch and go on.
expect() {
  # shellcheck disable=SC2053
  if [[ "$2" == $3 ]]; then ok "$1"; else echo "MISMATCH: $1: got '$2', want '$3'"; failed=1; fi
}
retry() { local n=0; until "$@"; do n=$((n + 1)); [[ ${n} -ge 6 ]] && return 1; sleep $((n * 5)); done; }
# fake_py: boto3 with fake credentials, every endpoint at the port-forward to
# moto and every other host behind a closed proxy port.
fake_py() {
  env -i PATH="${PATH}" HOME="${work}" \
    AWS_ACCESS_KEY_ID=testing AWS_SECRET_ACCESS_KEY=testing AWS_DEFAULT_REGION=us-west-2 \
    AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null AWS_EC2_METADATA_DISABLED=true \
    AWS_ENDPOINT_URL=http://127.0.0.1:15000 \
    HTTP_PROXY=http://127.0.0.1:9 HTTPS_PROXY=http://127.0.0.1:9 NO_PROXY=127.0.0.1,localhost \
    "${PY}" -I "$@"
}

echo "== cluster"
kind get clusters | grep -qx "${CLUSTER}" && kind delete cluster --name "${CLUSTER}"
kind create cluster --name "${CLUSTER}" --image "${NODE_IMAGE}" --kubeconfig "${KUBECONFIG}" --wait 120s

echo "== fake AWS"
MOTO_IMAGE="$(sed -n 's/^ *image: \(docker.io\/motoserver\/moto:.*\)$/\1/p' config/fake-aws/moto.yaml)"
retry crane pull --platform "linux/${arch}" "${MOTO_IMAGE}" "${work}/moto.tar"
kind load image-archive --name "${CLUSTER}" "${work}/moto.tar" >/dev/null
kubectl apply -f config/fake-aws/moto.yaml >/dev/null
# ".svc", not ".svc.cluster.local": moto reads every bucket name from the path
# on the latter, and the S3 controller puts it in the host name. Naming the
# endpoint a custom one keeps requests to the bare host path-style.
FAKE_AWS="http://moto.fake-aws.svc:5000"
kubectl -n fake-aws set env deploy/moto MOTO_S3_CUSTOM_ENDPOINTS="${FAKE_AWS}" >/dev/null
kubectl -n fake-aws rollout status deploy/moto --timeout=180s >/dev/null
# S3 clients ask <bucket>.<endpoint host>: resolve those names to moto too.
corefile="$(kubectl -n kube-system get configmap coredns -o jsonpath='{.data.Corefile}')"
corefile="$(awk '{print} /^ *ready *$/ {print "    rewrite name regex (.+)\\.moto\\.fake-aws\\.svc\\.cluster\\.local moto.fake-aws.svc.cluster.local answer auto"}' <<<"${corefile}")"
grep -q 'rewrite name regex' <<<"${corefile}" || fail "could not add the CoreDNS rewrite"
kubectl -n kube-system create configmap coredns --from-literal=Corefile="${corefile}" --dry-run=client -o yaml | kubectl apply -f - >/dev/null 2>&1
kubectl -n kube-system rollout restart deploy/coredns >/dev/null
kubectl -n kube-system rollout status deploy/coredns --timeout=120s >/dev/null
KUBE_HOST="$(kubectl get svc kubernetes -n default -o jsonpath='{.spec.clusterIP}')"
kubectl create namespace "${NS}" >/dev/null
kubectl -n "${NS}" create secret generic aws-creds \
  --from-literal=credentials=$'[default]\naws_access_key_id = testing\naws_secret_access_key = testing\n' >/dev/null

pin() { awk -v n="$1" -v f="$2" '$1=="-" && $2=="name:"{c=$3;next} c==n && $1==f":"{print $2;exit}' upstream.yaml; }
chart_dir() { # chart_dir <service>: the controller's Helm chart at the pin
  local svc="$1" mod="github.com/aws-controllers-k8s/$1-controller" dir
  if go list -m "${mod}" >/dev/null 2>&1; then
    go mod download "${mod}"
    dir="$(go list -m -f '{{.Dir}}' "${mod}")"
  else
    dir="${work}/src-${svc}"
    git init -q "${dir}"
    git -C "${dir}" fetch -q --depth 1 "https://${mod}" "$(pin "${svc}-controller" commit)"
    git -C "${dir}" checkout -q FETCH_HEAD
  fi
  echo "${dir}/helm"
}
for svc in rds ec2 s3; do
  version="$(pin "${svc}-controller" version)"
  image="public.ecr.aws/aws-controllers-k8s/${svc}-controller:${version#v}"
  echo "== ACK's ${svc}-controller ${version}"
  retry crane pull --platform "linux/${arch}" "${image}" "${work}/${svc}.tar"
  kind load image-archive --name "${CLUSTER}" "${work}/${svc}.tar" >/dev/null
  helm upgrade --install "ack-${svc}" "$(chart_dir "${svc}")" -n "${NS}" \
    --set aws.region=us-west-2 \
    --set aws.endpoint_url="${FAKE_AWS}" \
    --set aws.identity_endpoint_url="${FAKE_AWS}" \
    --set aws.allow_unsafe_aws_endpoint_urls=true \
    --set aws.credentials.secretName=aws-creds \
    --set log.level=debug \
    --set image.pullPolicy=IfNotPresent >/dev/null
  deploy="$(kubectl -n "${NS}" get deploy -l "app.kubernetes.io/name=${svc}-chart" -o jsonpath='{.items[0].metadata.name}')"
  # shellcheck disable=SC2046
  kubectl -n "${NS}" set env "deploy/${deploy}" $(go run ./hack/noaws env "${FAKE_AWS}" "${KUBE_HOST}") >/dev/null
  kubectl -n "${NS}" rollout status "deploy/${deploy}" --timeout=180s >/dev/null
done
kubectl get deploy -A -o json >"${work}/deployments.json"
go run ./hack/noaws verify-deployments <"${work}/deployments.json" || fail "an AWS client in the cluster could reach real AWS"
kubectl -n fake-aws port-forward svc/moto 15000:5000 >/dev/null 2>&1 &
pf_pid=$!
sleep 3

# cloud <what> <name>: moto's view of the resource.
cloud() {
  fake_py - "$@" <<'EOF'
import sys, boto3, json
what, key = sys.argv[1], sys.argv[2]
def p(d): print("cloud:", json.dumps(d, default=str, sort_keys=True))
if what == "db":
    d = boto3.client("rds").describe_db_instances(DBInstanceIdentifier=key)["DBInstances"][0]
    p({k: d.get(k) for k in ("Engine", "AvailabilityZone", "StorageEncrypted", "MasterUsername", "InstanceCreateTime", "PendingModifiedValues")})
elif what == "bucket":
    s3 = boto3.client("s3")
    p({b["Name"]: s3.get_bucket_location(Bucket=b["Name"]).get("LocationConstraint") for b in s3.list_buckets()["Buckets"]})
elif what == "subnet":
    p([{k: s.get(k) for k in ("SubnetId", "CidrBlock", "AvailabilityZone", "VpcId")} for s in boto3.client("ec2").describe_subnets(Filters=[{"Name": "tag:case", "Values": [key]}])["Subnets"]])
elif what == "vpc":
    p([{"VpcId": v["VpcId"], "CidrBlock": v["CidrBlock"], "assoc": [(a["CidrBlock"], a["CidrBlockState"]["State"]) for a in v.get("CidrBlockAssociationSet", [])]} for v in boto3.client("ec2").describe_vpcs(Filters=[{"Name": "tag:case", "Values": [key]}])["Vpcs"]])
elif what == "sg":
    p([{k: g.get(k) for k in ("GroupId", "GroupName", "Description")} for g in boto3.client("ec2").describe_security_groups(Filters=[{"Name": "group-name", "Values": [key]}])["SecurityGroups"]])
EOF
}

# show <resource> <name> <jsonpath of the spec field> <cloud what> <cloud key>
show() {
  local res="$1" name="$2" field="$3"
  echo "spec ${field}: $(kubectl get "${res}" "${name}" -o jsonpath="{${field}}")"
  echo "generation: $(kubectl get "${res}" "${name}" -o jsonpath='{.metadata.generation}')  id: $(kubectl get "${res}" "${name}" -o jsonpath='{.status.ackResourceMetadata.arn}{.status.vpcID}{.status.subnetID}{.status.id}')"
  kubectl get "${res}" "${name}" -o jsonpath='{range .status.conditions[*]}condition: {.type}={.status} reason={.reason} message={.message}{"\n"}{end}'
  cloud "$4" "$5" | tee "${work}/cloud"
}
ready() { kubectl get "$1" "$2" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}'; }
events() { kubectl get events --field-selector "involvedObject.name=$1" -o custom-columns=TYPE:.type,REASON:.reason,MESSAGE:.message --no-headers 2>/dev/null | sed 's/^/event: /' | grep . || echo "events: none"; }
logs_since() { # logs_since <service> <name> <since>
  local deploy
  deploy="$(kubectl -n "${NS}" get deploy -l "app.kubernetes.io/name=$1-chart" -o jsonpath='{.items[0].metadata.name}')"
  kubectl -n "${NS}" logs "deploy/${deploy}" --since-time="$3" >"${work}/log"
  grep "\"name\":\"$2\"" "${work}/log" | grep -E 'desired resource state|updated resource|"error"|Reconciler error|already exists|skipp|Terminal' >"${work}/lines" || true
  echo "log lines matching (delta / updated / error): $(wc -l <"${work}/lines")"
  sed -E 's/^\{"level":"([a-z]+)","ts":"[^"]*",/log: \1 /' "${work}/lines" | cut -c1-600 | awk '!seen[substr($0,1,200)]++' | head -8
}
# synced <resource> <name>: wait for ACK.ResourceSynced=True; where it never
# comes, print why, mark the run failed and go on, so the cases that follow
# still run.
synced() {
  kubectl wait "$1" "$2" --for=condition=ACK.ResourceSynced --timeout=240s >/dev/null && return 0
  echo "NOT SYNCED: $1/$2"
  failed=1
  kubectl get "$1" "$2" -o jsonpath='{range .status.conditions[*]}condition: {.type}={.status} message={.message}{"\n"}{end}' | cut -c1-600
  local svc deploy
  svc="${1#*.}" && svc="${svc%%.*}"
  deploy="$(kubectl -n "${NS}" get deploy -l "app.kubernetes.io/name=${svc}-chart" -o jsonpath='{.items[0].metadata.name}')"
  kubectl -n "${NS}" logs "deploy/${deploy}" | grep "\"name\":\"$2\"" | tail -15 | cut -c1-900 || true
}

# change <case> <service> <resource> <name> <jsonpath> <merge patch> <revert patch> <cloud what> <cloud key> \
#        <admission: accepted|refused> <Ready after the change> <text moto's line holds after the change>
# annotate:<k>=<v> in place of a patch runs kubectl annotate.
apply_change() {
  if [[ "$3" == annotate:* ]]; then kubectl annotate "$1" "$2" "${3#annotate:}" --overwrite 2>&1
  else kubectl patch "$1" "$2" --type=merge -p "$3" 2>&1; fi
}
change() {
  local label="$1" svc="$2" res="$3" name="$4" field="$5" patch="$6" revert="$7" what="$8" key="$9" since out admission
  local want_admission="${10}" want_ready="${11}" want_cloud="${12}"
  [[ "${label}" == *"${ONLY:-}"* ]] || return 0
  echo
  echo "######## ${label}"
  echo "--- before"; show "${res}" "${name}" "${field}" "${what}" "${key}"
  since="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "--- change: ${patch}"
  if out="$(apply_change "${res}" "${name}" "${patch}")"; then admission=accepted; else admission=refused; fi
  echo "admission: ${admission}: ${out}"
  sleep "${SETTLE}"
  show "${res}" "${name}" "${field}" "${what}" "${key}"; events "${name}"; logs_since "${svc}" "${name}" "${since}"
  expect "${label}: admission" "${admission}" "${want_admission}"
  [[ "${want_ready}" == - ]] || expect "${label}: Ready after the change" "$(ready "${res}" "${name}")" "${want_ready}"
  [[ "${want_cloud}" == - ]] || expect "${label}: moto after the change" "$(cat "${work}/cloud")" "*${want_cloud}*"
  since="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "--- revert: ${revert}"
  if out="$(apply_change "${res}" "${name}" "${revert}")"; then echo "admission: accepted: ${out}"; else echo "admission: REFUSED: ${out}"; fi
  sleep "${SETTLE}"
  show "${res}" "${name}" "${field}" "${what}" "${key}"; logs_since "${svc}" "${name}" "${since}"
  [[ "${want_ready}" == - ]] || expect "${label}: Ready after the revert" "$(ready "${res}" "${name}")" True
}

# REFS_ONLY=1 skips the immutable-field cases.
if [[ "${REFS_ONLY:-0}" != 1 ]]; then
echo "== objects"
kubectl create secret generic db-pass --from-literal=password=fake-password-123 >/dev/null
db() { # db <name>
  cat <<EOF | kubectl apply -f - >/dev/null
apiVersion: rds.services.k8s.aws/v1alpha1
kind: DBInstance
metadata: {name: $1}
spec:
  dbInstanceIdentifier: $1
  engine: mysql
  dbInstanceClass: db.t3.micro
  allocatedStorage: 20
  availabilityZone: us-west-2a
  storageEncrypted: false
  masterUsername: admin
  masterUserPassword: {name: db-pass, key: password}
EOF
}
for n in db-az db-engine db-encrypted db-user; do db "${n}"; done
cat <<'EOF' | kubectl apply -f - >/dev/null
apiVersion: s3.services.k8s.aws/v1alpha1
kind: Bucket
metadata: {name: bucket-name}
spec: {name: immutable-test-name}
---
apiVersion: ec2.services.k8s.aws/v1alpha1
kind: VPC
metadata: {name: vpc-cidr}
spec:
  cidrBlocks: ["10.20.0.0/16"]
  tags: [{key: case, value: vpc-cidr}]
---
apiVersion: ec2.services.k8s.aws/v1alpha1
kind: VPC
metadata: {name: vpc-parent}
spec: {cidrBlocks: ["10.30.0.0/16"]}
---
apiVersion: ec2.services.k8s.aws/v1alpha1
kind: Subnet
metadata: {name: subnet-cidr}
spec:
  cidrBlock: 10.30.1.0/24
  availabilityZone: us-west-2a
  vpcRef: {from: {name: vpc-parent}}
  tags: [{key: case, value: subnet-cidr}]
---
apiVersion: ec2.services.k8s.aws/v1alpha1
kind: Subnet
metadata: {name: subnet-az}
spec:
  cidrBlock: 10.30.2.0/24
  availabilityZone: us-west-2a
  vpcRef: {from: {name: vpc-parent}}
  tags: [{key: case, value: subnet-az}]
---
apiVersion: ec2.services.k8s.aws/v1alpha1
kind: SecurityGroup
metadata: {name: sg-desc}
spec:
  name: immutable-test-sg
  description: first
  vpcRef: {from: {name: vpc-parent}}
EOF
for n in db-az db-engine db-encrypted db-user; do synced dbinstances.rds.services.k8s.aws "${n}"; done
# Not waited on: the s3-controller panics reading a bucket back from moto, so
# this object never syncs. Its case is the CRD rule, which needs no sync.
synced vpcs.ec2.services.k8s.aws vpc-cidr
synced subnets.ec2.services.k8s.aws subnet-cidr
synced subnets.ec2.services.k8s.aws subnet-az
synced securitygroups.ec2.services.k8s.aws sg-desc
[[ "${failed}" != 0 ]] || ok "every object synced"

DB=dbinstances.rds.services.k8s.aws
S=subnets.ec2.services.k8s.aws
change "RDS DBInstance availabilityZone (marked immutable)" rds $DB db-az .spec.availabilityZone \
  '{"spec":{"availabilityZone":"us-west-2b"}}' '{"spec":{"availabilityZone":"us-west-2a"}}' db db-az refused True '"AvailabilityZone": "us-west-2a"'
change "RDS DBInstance engine (not marked)" rds $DB db-engine .spec.engine \
  '{"spec":{"engine":"postgres"}}' '{"spec":{"engine":"mysql"}}' db db-engine accepted True '"Engine": "postgres"'
change "RDS DBInstance storageEncrypted (not marked, not in ModifyDBInstance)" rds $DB db-encrypted .spec.storageEncrypted \
  '{"spec":{"storageEncrypted":true}}' '{"spec":{"storageEncrypted":false}}' db db-encrypted accepted False '"StorageEncrypted": false'
change "RDS DBInstance masterUsername (compare ignored)" rds $DB db-user .spec.masterUsername \
  '{"spec":{"masterUsername":"other"}}' '{"spec":{"masterUsername":"admin"}}' db db-user accepted False '"MasterUsername": "admin"'
change "S3 Bucket name (marked immutable)" s3 buckets.s3.services.k8s.aws bucket-name .spec.name \
  '{"spec":{"name":"immutable-test-renamed"}}' '{"spec":{"name":"immutable-test-name"}}' bucket - refused - -
change "EC2 VPC region annotation (the runtime, every kind)" ec2 vpcs.ec2.services.k8s.aws vpc-cidr '.metadata.annotations.services\.k8s\.aws/region' \
  'annotate:services.k8s.aws/region=eu-west-1' 'annotate:services.k8s.aws/region=us-west-2' vpc vpc-cidr accepted True '"CidrBlock": "10.20.0.0/16"'
if [[ "VPC region annotation" == *"${ONLY:-}"* ]]; then
  # An annotation edit bumps no generation, so the runtime does not reconcile
  # it. A spec edit does: the refusal is then logged and no status is written.
  refusals() {
    kubectl -n "${NS}" logs "deploy/$(kubectl -n "${NS}" get deploy -l app.kubernetes.io/name=ec2-chart -o jsonpath='{.items[0].metadata.name}')" |
      grep -c 'already exists in region' || true
  }
  V=vpcs.ec2.services.k8s.aws
  expect "region annotation alone: not reconciled" "$(refusals)" 0
  kubectl annotate "$V" vpc-cidr services.k8s.aws/region=eu-west-1 --overwrite >/dev/null
  kubectl patch "$V" vpc-cidr --type=merge -p '{"spec":{"tags":[{"key":"case","value":"vpc-cidr"},{"key":"touch","value":"1"}]}}' >/dev/null
  sleep "${SETTLE}"
  echo "--- region annotation, then a spec edit"
  kubectl get "$V" vpc-cidr -o jsonpath='{range .status.conditions[*]}condition: {.type}={.status} message={.message}{"\n"}{end}'
  expect "region annotation, then a spec edit: the controller logs the refusal" "$(refusals)" '[1-9]*'
  expect "region annotation, then a spec edit: still Ready" "$(ready "$V" vpc-cidr)" True
  kubectl annotate "$V" vpc-cidr services.k8s.aws/region=us-west-2 --overwrite >/dev/null
fi
change "EC2 VPC primary CIDR block (not marked)" ec2 vpcs.ec2.services.k8s.aws vpc-cidr .spec.cidrBlocks \
  '{"spec":{"cidrBlocks":["10.40.0.0/16"]}}' '{"spec":{"cidrBlocks":["10.20.0.0/16"]}}' vpc vpc-cidr accepted False '"CidrBlock": "10.20.0.0/16"'
change "EC2 Subnet cidrBlock (not marked)" ec2 $S subnet-cidr .spec.cidrBlock \
  '{"spec":{"cidrBlock":"10.30.9.0/24"}}' '{"spec":{"cidrBlock":"10.30.1.0/24"}}' subnet subnet-cidr accepted True '"CidrBlock": "10.30.1.0/24"'
change "EC2 Subnet availabilityZone (not marked)" ec2 $S subnet-az .spec.availabilityZone \
  '{"spec":{"availabilityZone":"us-west-2b"}}' '{"spec":{"availabilityZone":"us-west-2a"}}' subnet subnet-az accepted True '"AvailabilityZone": "us-west-2a"'
change "EC2 SecurityGroup description (marked immutable)" ec2 securitygroups.ec2.services.k8s.aws sg-desc .spec.description \
  '{"spec":{"description":"second"}}' '{"spec":{"description":"first"}}' sg immutable-test-sg refused True '"Description": "first"'
fi

######## Outputs and references across objects
echo
echo "== outputs and references across objects"
kubectl apply -f - >/dev/null <<'REFS'
apiVersion: ec2.services.k8s.aws/v1alpha1
kind: VPC
metadata: {name: ref-vpc}
spec: {cidrBlocks: ["10.50.0.0/16"]}
---
apiVersion: ec2.services.k8s.aws/v1alpha1
kind: Subnet
metadata: {name: ref-subnet-a}
spec: {cidrBlock: 10.50.1.0/24, availabilityZone: us-west-2a, vpcRef: {from: {name: ref-vpc}}}
---
apiVersion: ec2.services.k8s.aws/v1alpha1
kind: Subnet
metadata: {name: ref-subnet-b}
spec: {cidrBlock: 10.50.2.0/24, availabilityZone: us-west-2b, vpcRef: {from: {name: ref-vpc}}}
REFS
synced vpcs.ec2.services.k8s.aws ref-vpc
synced subnets.ec2.services.k8s.aws ref-subnet-a
synced subnets.ec2.services.k8s.aws ref-subnet-b
vpc_id="$(kubectl get vpcs.ec2.services.k8s.aws ref-vpc -o jsonpath='{.status.vpcID}')"
sub_a="$(kubectl get subnets.ec2.services.k8s.aws ref-subnet-a -o jsonpath='{.status.subnetID}')"
sub_b="$(kubectl get subnets.ec2.services.k8s.aws ref-subnet-b -o jsonpath='{.status.subnetID}')"
echo "VPC status.vpcID=${vpc_id}"
echo "Subnet status.subnetID: a=${sub_a} b=${sub_b}"
[[ "${vpc_id}" == vpc-* && "${sub_a}" == subnet-* && "${sub_b}" == subnet-* ]] || fail "status IDs are not filled"

SNG=dbsubnetgroups.rds.services.k8s.aws
group() { # group <name> <namespace> <subnet lines>
  printf 'apiVersion: rds.services.k8s.aws/v1alpha1\nkind: DBSubnetGroup\nmetadata: {name: %s, namespace: %s}\nspec:\n  name: %s\n  description: refs\n%s\n' "$1" "$2" "$1" "$3" |
    kubectl apply -f - 2>&1
}
refs_to() { # refs_to <from.namespace or empty>
  local ns=""
  [[ -n "$1" ]] && ns=", namespace: $1"
  printf '  subnetRefs:\n  - from: {name: ref-subnet-a%s}\n  - from: {name: ref-subnet-b%s}' "${ns}" "${ns}"
}
report_group() { # report_group <name> <namespace>
  local i=0
  while ((i < 24)); do
    [[ "$(kubectl -n "$2" get "${SNG}" "$1" -o jsonpath='{.status.conditions[?(@.type=="ACK.ResourceSynced")].status}')" == True ]] && break
    sleep 5
    i=$((i + 1))
  done
  echo "--- $2/$1"
  echo "spec.subnetIDs: $(kubectl -n "$2" get "${SNG}" "$1" -o jsonpath='{.spec.subnetIDs}')"
  echo "spec.subnetRefs: $(kubectl -n "$2" get "${SNG}" "$1" -o jsonpath='{.spec.subnetRefs}')"
  kubectl -n "$2" get "${SNG}" "$1" -o jsonpath='{range .status.conditions[*]}condition: {.type}={.status} reason={.reason} message={.message}{"\n"}{end}' | cut -c1-600
  echo "status.subnets: $(kubectl -n "$2" get "${SNG}" "$1" -o jsonpath='{.status.subnets[*].subnetIdentifier}')"
}
ready_in() { kubectl -n "$1" get "${SNG}" "$2" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}'; }
kubectl create namespace team-b >/dev/null
echo "rds controller's rights on ec2 subnets:"
kubectl get clusterrole -o json | fake_py -c 'import sys,json
for r in json.load(sys.stdin)["items"]:
    for u in r.get("rules", []):
        if "rds" in r["metadata"]["name"] and "ec2.services.k8s.aws" in u.get("apiGroups", []):
            print(" ", r["metadata"]["name"], u["resources"], u["verbs"])'
rds_deploy="$(kubectl -n "${NS}" get deploy -l app.kubernetes.io/name=rds-chart -o jsonpath='{.items[0].metadata.name}')"
echo "rds controller args: $(kubectl -n "${NS}" get deploy "${rds_deploy}" -o jsonpath='{.spec.template.spec.containers[0].args}')"
echo
echo "== (a) raw IDs"
group by-id default "$(printf '  subnetIDs: ["%s", "%s"]' "${sub_a}" "${sub_b}")"
report_group by-id default
expect "raw IDs: Ready" "$(ready_in default by-id)" True
echo
echo "== (b) subnetRefs, same namespace"
group by-ref default "$(refs_to '')"
report_group by-ref default
expect "subnetRefs, same namespace: Ready" "$(ready_in default by-ref)" True
echo
echo "== (b) subnetRefs, from.namespace=default in team-b, default flags"
group by-ref-cross team-b "$(refs_to default)"
report_group by-ref-cross team-b
expect "cross-namespace reference refused by default" "$(kubectl -n team-b get "${SNG}" by-ref-cross -o jsonpath='{.status.conditions[?(@.type=="ACK.ReferencesResolved")].reason}')" '*cross-namespace resource reference is not allowed*'
echo
echo "== (b) the same with --enable-cross-namespace=true"
kubectl -n "${NS}" patch deploy "${rds_deploy}" --type=json \
  -p '[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--enable-cross-namespace=true"}]' >/dev/null
kubectl -n "${NS}" rollout status "deploy/${rds_deploy}" --timeout=180s >/dev/null
report_group by-ref-cross team-b
expect "cross-namespace reference with --enable-cross-namespace: Ready" "$(ready_in team-b by-ref-cross)" True

echo
[[ "${failed}" == 0 ]] || fail "some outcomes differ from the ones recorded (MISMATCH above)"
echo "all checks passed"

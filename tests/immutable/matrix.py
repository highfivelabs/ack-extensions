# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""The mutation matrix's cases and runner (tests/immutable/matrix.sh).

    matrix.py KUBECONFIG OUT ONLY SETTLE POLICY

Every case has its own object. All objects are made, then every change is
applied at once, recorded after SETTLE seconds, reverted and recorded again.
"""

import json
import os
import secrets
import subprocess
import sys
import time

import boto3

KUBECONFIG, OUT, ONLY = sys.argv[1], sys.argv[2], sys.argv[3]
TERMS = [t.strip() for t in ONLY.split(",") if t.strip()]
if ONLY and not TERMS:
    sys.exit(f"matrix: ONLY={ONLY!r} names no case")
SETTLE = int(sys.argv[4])
POLICY = sys.argv[5] == "1"

# A live run (hack/live/matrix.sh) names everything under the marks the
# live-test role allows; without MATRIX_LIVE the names are moto's.
LIVE = os.environ.get("MATRIX_LIVE") == "1"
PREFIX = os.environ.get("MATRIX_PREFIX", "")
DOMAIN = os.environ.get("MATRIX_DOMAIN", "matrix.test")
BUCKET = PREFIX + os.environ.get("MATRIX_RUN", "") + "-" if LIVE else "matrix-"
BOUNDARY = os.environ.get("MATRIX_BOUNDARY", "")
# What answers, as distinct from LIVE's names: a dry run has both.
# The target is moto, aws-emulator or aws (hack/live/matrix.sh).
TARGET = os.environ.get("MATRIX_TARGET", "moto")
MOTO_SERVICES = os.environ.get("MATRIX_MOTO_SERVICES", "").split()
MOTO = TARGET == "moto"
RDS_ON_MOTO = MOTO or "rds" in MOTO_SERVICES
FAKE = TARGET != "aws"
WAIT = int(os.environ.get("MATRIX_WAIT", "420"))
# All the waits together stop here, so a stuck object still leaves time to
# write the table inside the job's limit.
BUDGET = int(os.environ.get("MATRIX_BUDGET", "0"))
DEADLINE = time.time() + BUDGET if BUDGET else float("inf")
REGION = os.environ.get("AWS_DEFAULT_REGION", "us-west-2")
AZ_A, AZ_B = REGION + "a", REGION + "b"
IAM_PATH = "/" + PREFIX if LIVE else "/"
PASSWORD = "Aa1-" + secrets.token_hex(12) if LIVE else "fake-password-123"


def n(name):
    """The name a resource has in the cloud."""
    return PREFIX + name


with open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "iam-names.txt")) as f:
    IAM_NAMES = {tuple(line.split()) for line in f if line.strip() and not line.startswith("#")}


def listed(kind, spec):
    """A live run's cleanup finds IAM by name only (iam-names.txt)."""
    if LIVE and kind in ("Role", "Policy") and "name" in spec:
        if (kind.lower(), spec["name"].removeprefix(PREFIX)) not in IAM_NAMES:
            raise SystemExit(f"matrix: {kind} {spec['name']} is not in tests/immutable/iam-names.txt")

# What patches/ closed (docs/mutation-matrix.md): with the install's admission
# policies, released ACK must refuse each at admission, naming the field.
REFUSED_BY_POLICY = {
    "vpc-tenancy": "instanceTenancy", "sn-cidr": "cidrBlock", "sn-az": "availabilityZone",
    "sg-vpc": "vpcID", "sg-name": "name", "rt-vpc": "vpcID", "rt-ref": "vpcRef",
    "nat-subnet": "subnetID", "role-path": "path", "pol-desc": "description",
    "db-enc": "storageEncrypted", "db-name": "dbInstanceIdentifier", "dbsg-name": "name",
    "eks-role": "roleARN", "eks-name": "name",
}


def kubectl(*args, stdin=None):
    p = subprocess.run(["kubectl", "--kubeconfig", KUBECONFIG, *args], input=stdin,
                       capture_output=True, text=True)
    return p.returncode, (p.stdout + p.stderr).strip()


# Each service at the fake that answers it (cluster.sh's FAKE_PY_ENDPOINTS: a
# JSON map of service to URL); a service not in it, at AWS_ENDPOINT_URL.
ENDPOINTS = json.loads(os.environ.get("FAKE_PY_ENDPOINTS") or "{}")


def client(service):
    url = ENDPOINTS.get("iam" if service == "sts" else service)
    return boto3.client(service, endpoint_url=url) if url else boto3.client(service)


GROUP = {"ec2": "ec2", "iam": "iam", "kms": "kms", "rds": "rds", "s3": "s3",
         "route53": "route53", "eks": "eks"}


def res(obj):
    return f"{obj['kind'].lower()}.{GROUP[obj['svc']]}.services.k8s.aws"


def obj(svc, kind, name, spec):
    listed(kind, spec)
    if kind == "Role" and BOUNDARY:
        spec = {**spec, "permissionsBoundary": BOUNDARY}
    return {"svc": svc, "kind": kind, "name": name, "spec": spec}


def apply(o):
    doc = {"apiVersion": f"{o['svc']}.services.k8s.aws/v1alpha1", "kind": o["kind"],
           "metadata": {"name": o["name"]}, "spec": o["spec"]}
    code, out = kubectl("apply", "-f", "-", stdin=json.dumps(doc))
    if code:
        print(f"APPLY FAILED {o['kind']}/{o['name']}: {out}")


def get(o):
    code, out = kubectl("get", res(o), o["name"], "-o", "json")
    if code:
        return {}
    # kubectl's warnings share the stream with the JSON: take the object.
    return json.loads(out[out.index("{"):out.rindex("}") + 1])


def conditions(o):
    return {c["type"]: c for c in get(o).get("status", {}).get("conditions", [])}


def says(o):
    c = conditions(o)
    out = [f"{short}={c[t]['status']}" for t, short in
           (("Ready", "Ready"), ("ACK.ResourceSynced", "Synced")) if t in c]
    for t in ("ACK.Terminal", "ACK.Recoverable"):
        if c.get(t, {}).get("status") == "True":
            out.append(f"{t[4:]}: {c[t].get('message', '')[:110]}")
    return ", ".join(out) or "no conditions"


def ready(o):
    return conditions(o).get("Ready", {}).get("status") == "True"


def wait(objects, seconds=WAIT):
    end = min(time.time() + seconds, DEADLINE)
    report = time.time() + 300
    pending, terminal = list(objects), []
    while pending and time.time() < end:
        waiting = []
        for o in pending:
            c = conditions(o)
            if c.get("Ready", {}).get("status") == "True":
                continue
            # A terminal object never becomes Ready: waiting tells nothing.
            (terminal if c.get("ACK.Terminal", {}).get("status") == "True" else waiting).append(o)
        pending = waiting
        if pending and time.time() > report:
            report += 300
            print("waiting for " + ", ".join(f"{o['kind']}/{o['name']}" for o in pending))
        time.sleep(5)
    pending += terminal
    for o in pending:
        print(f"NOT READY: {o['kind']}/{o['name']}: {says(o)}")
    return pending


def status(o, *path):
    v = get(o).get("status", {})
    for p in path:
        v = (v or {}).get(p)
    return v


def cloud(fn):
    try:
        return fn()
    except Exception as e:  # not found, or the fake cannot answer
        return f"error: {type(e).__name__}"


# ---------------------------------------------------------------- parents
TRUST = json.dumps({"Version": "2012-10-17", "Statement": [
    {"Effect": "Allow", "Principal": {"Service": "eks.amazonaws.com"}, "Action": "sts:AssumeRole"}]})


def doc(action):
    return json.dumps({"Version": "2012-10-17", "Statement": [
        {"Effect": "Allow", "Action": action, "Resource": "*"}]})


vpc = obj("ec2", "VPC", "p-vpc", {"cidrBlocks": ["10.60.0.0/16"]})
# The second VPC is the tags case's own, which keeps the run to four VPCs:
# an account allows five in a region, its default one among them.
vpc2 = obj("ec2", "VPC", "vpc-tag", {"cidrBlocks": ["10.62.0.0/16"], "tags": [{"key": "env", "value": "a"}]})
apply(vpc)
apply(vpc2)
wait([vpc, vpc2])
VPC, VPC2 = status(vpc, "vpcID"), status(vpc2, "vpcID")

sn_a = obj("ec2", "Subnet", "p-a", {"cidrBlock": "10.60.1.0/24", "availabilityZone": AZ_A, "vpcID": VPC})
sn_b = obj("ec2", "Subnet", "p-b", {"cidrBlock": "10.60.2.0/24", "availabilityZone": AZ_B, "vpcID": VPC})
igw = obj("ec2", "InternetGateway", "p-igw", {"vpc": VPC})
eip = obj("ec2", "ElasticIPAddress", "p-eip", {"tags": [{"key": "a", "value": "b"}]})
zone = obj("route53", "HostedZone", "p-zone", {"name": f"parent.{DOMAIN}"})
zone2 = obj("route53", "HostedZone", "p-zone2", {"name": f"parent2.{DOMAIN}"})
role_a = obj("iam", "Role", "p-role-a", {"name": n("matrix-eks-a"), "assumeRolePolicyDocument": TRUST})
role_b = obj("iam", "Role", "p-role-b", {"name": n("matrix-eks-b"), "assumeRolePolicyDocument": TRUST})
parents = [sn_a, sn_b, igw, eip, zone, zone2, role_a, role_b]
for o in parents:
    apply(o)
wait(parents)
SN_A, SN_B = status(sn_a, "subnetID"), status(sn_b, "subnetID")
IGW, EIP = status(igw, "internetGatewayID"), status(eip, "allocationID")
ZONE, ZONE2 = [(status(z, "id") or "").split("/")[-1] for z in (zone, zone2)]
ROLE_A, ROLE_B = [status(r, "ackResourceMetadata", "arn") for r in (role_a, role_b)]
kubectl("create", "secret", "generic", "db-pass", f"--from-literal=password={PASSWORD}")


if LIVE:
    # Databases go in the run's own subnets: an account may have no default VPC.
    dbsg_parent = obj("rds", "DBSubnetGroup", "p-dbsg",
                      {"name": n("dbsg-parent"), "description": "a", "subnetIDs": [SN_A, SN_B]})
    apply(dbsg_parent)
    wait([dbsg_parent])


# ---------------------------------------------------------------- readers
def ec2_one(call, key, idkey, idval):
    return getattr(client("ec2"), call)(**{idkey: [idval]})[key][0]


def subnet(o):
    return ec2_one("describe_subnets", "Subnets", "SubnetIds", status(o, "subnetID"))


def sg(o):
    return ec2_one("describe_security_groups", "SecurityGroups", "GroupIds", status(o, "id"))


def rtb(o):
    return ec2_one("describe_route_tables", "RouteTables", "RouteTableIds", status(o, "routeTableID"))


def nat(o):
    return ec2_one("describe_nat_gateways", "NatGateways", "NatGatewayIds", status(o, "natGatewayID"))


def zones():
    return {z["Name"].rstrip("."): z for z in client("route53").list_hosted_zones()["HostedZones"]}


def records(zid):
    return {r["Name"].rstrip("."): r for r in
            client("route53").list_resource_record_sets(HostedZoneId=zid)["ResourceRecordSets"] if r["Type"] == "A"}


def exists(fn):
    try:
        fn()
        return True
    except Exception:
        return False


def names(new_exists, old_exists):
    return {"new": new_exists, "old": old_exists}


RENAMED = {"new": True, "old": False}


def db(i):
    return client("rds").describe_db_instances(DBInstanceIdentifier=i)["DBInstances"][0]


def dbsg(name):
    return client("rds").describe_db_subnet_groups(DBSubnetGroupName=name)["DBSubnetGroups"][0]


def role(name):
    return client("iam").get_role(RoleName=name)["Role"]


def policy(name):
    # By ARN: the live-test role may not list policies.
    account = client("sts").get_caller_identity()["Account"]
    return client("iam").get_policy(PolicyArn=f"arn:aws:iam::{account}:policy/{name}")["Policy"]


def cluster(name):
    return client("eks").describe_cluster(name=name)["cluster"]


# ---------------------------------------------------------------- cases
CASES = []


def case(label, cls, o, change, want, read, revert=None):
    """change is a spec merge patch; revert puts back the same keys."""
    if TERMS and not any(t in f"{o['kind']} {cls} {label}" for t in TERMS):
        return
    back = revert or {k: o["spec"].get(k) for k in change}
    listed(o["kind"], change)
    CASES.append({"label": label, "cls": cls, "o": o, "change": change, "back": back,
                  "want": want, "read": lambda: cloud(read)})


# EC2
o = vpc2
case("tags", "in-place", o, {"tags": [{"key": "env", "value": "b"}]}, "b",
     lambda o=o: {t["Key"]: t["Value"] for t in ec2_one("describe_vpcs", "Vpcs", "VpcIds", status(o, "vpcID"))["Tags"]}.get("env"))
o = obj("ec2", "VPC", "vpc-cidr", {"cidrBlocks": ["10.63.0.0/16"]})
case("cidrBlocks (primary)", "create-only", o, {"cidrBlocks": ["10.64.0.0/16"]}, "10.64.0.0/16",
     lambda o=o: ec2_one("describe_vpcs", "Vpcs", "VpcIds", status(o, "vpcID"))["CidrBlock"])
o = obj("ec2", "VPC", "vpc-tenancy", {"cidrBlocks": ["10.65.0.0/16"], "instanceTenancy": "default"})
case("instanceTenancy (conditional)", "create-only", o, {"instanceTenancy": "dedicated"}, "dedicated",
     lambda o=o: ec2_one("describe_vpcs", "Vpcs", "VpcIds", status(o, "vpcID"))["InstanceTenancy"])
o = obj("ec2", "Subnet", "sn-ip", {"cidrBlock": "10.60.10.0/24", "availabilityZone": AZ_A, "vpcID": VPC, "mapPublicIPOnLaunch": False})
case("mapPublicIPOnLaunch", "in-place", o, {"mapPublicIPOnLaunch": True}, True, lambda o=o: subnet(o)["MapPublicIpOnLaunch"])
o = obj("ec2", "Subnet", "sn-cidr", {"cidrBlock": "10.60.11.0/24", "availabilityZone": AZ_A, "vpcID": VPC})
case("cidrBlock", "create-only", o, {"cidrBlock": "10.60.12.0/24"}, "10.60.12.0/24", lambda o=o: subnet(o)["CidrBlock"])
o = obj("ec2", "Subnet", "sn-az", {"cidrBlock": "10.60.13.0/24", "availabilityZone": AZ_A, "vpcID": VPC})
case("availabilityZone", "create-only", o, {"availabilityZone": AZ_B}, AZ_B,
     lambda o=o: subnet(o)["AvailabilityZone"])
# A group's name may not start with "sg-" (AWS and AWS Emulator refuse it; moto
# does not), so the cloud names carry another start.
rule = lambda port: [{"ipProtocol": "tcp", "fromPort": port, "toPort": port, "ipRanges": [{"cidrIP": "10.0.0.0/8"}]}]
o = obj("ec2", "SecurityGroup", "sg-rules", {"name": n("matrix-sg-rules"), "description": "d", "vpcID": VPC, "ingressRules": rule(443)})
case("ingressRules", "in-place", o, {"ingressRules": rule(8443)}, [8443],
     lambda o=o: [p["FromPort"] for p in sg(o)["IpPermissions"]])
o = obj("ec2", "SecurityGroup", "sg-vpc", {"name": n("matrix-sg-vpc"), "description": "d", "vpcID": VPC})
case("vpcID", "create-only", o, {"vpcID": VPC2}, VPC2, lambda o=o: sg(o)["VpcId"])
o = obj("ec2", "SecurityGroup", "sg-name", {"name": n("matrix-sg-name-old"), "description": "d", "vpcID": VPC})
sgn = lambda n: bool(client("ec2").describe_security_groups(Filters=[{"Name": "group-name", "Values": [n]}])["SecurityGroups"])
case("name", "name", o, {"name": n("matrix-sg-name-new")}, RENAMED,
     lambda: names(sgn(n("matrix-sg-name-new")), sgn(n("matrix-sg-name-old"))))
route = [{"destinationCIDRBlock": "0.0.0.0/0", "gatewayID": IGW}]
o = obj("ec2", "RouteTable", "rt-routes", {"vpcID": VPC, "routes": []})
case("routes", "in-place", o, {"routes": route}, True,
     lambda o=o: any(r.get("GatewayId") == IGW for r in rtb(o)["Routes"]), revert={"routes": []})
o = obj("ec2", "RouteTable", "rt-vpc", {"vpcID": VPC})
case("vpcID", "create-only", o, {"vpcID": VPC2}, VPC2, lambda o=o: rtb(o)["VpcId"])
# By reference: the ID never lands in the spec, so a rule on `vpcID` cannot see it.
o = obj("ec2", "RouteTable", "rt-ref", {"vpcRef": {"from": {"name": "p-vpc"}}})
case("vpcRef", "create-only", o, {"vpcRef": {"from": {"name": vpc2["name"]}}}, VPC2, lambda o=o: rtb(o)["VpcId"])
o = obj("ec2", "NATGateway", "nat-tag", {"subnetID": SN_A, "allocationID": EIP, "tags": [{"key": "env", "value": "a"}]})
case("tags", "in-place", o, {"tags": [{"key": "env", "value": "b"}]}, "b",
     lambda o=o: {t["Key"]: t["Value"] for t in nat(o)["Tags"]}.get("env"))
o = obj("ec2", "NATGateway", "nat-subnet", {"subnetID": SN_A, "connectivityType": "private"})
case("subnetID", "create-only", o, {"subnetID": SN_B}, SN_B, lambda o=o: nat(o)["SubnetId"])

# Route 53
o = obj("route53", "HostedZone", "hz-comment", {"name": f"comment.{DOMAIN}", "hostedZoneConfig": {"comment": "a"}})
case("hostedZoneConfig.comment", "in-place", o, {"hostedZoneConfig": {"comment": "b"}}, "b",
     lambda: zones()[f"comment.{DOMAIN}"]["Config"].get("Comment"))
o = obj("route53", "HostedZone", "hz-name", {"name": f"old.{DOMAIN}"})
case("name", "name", o, {"name": f"new.{DOMAIN}"}, RENAMED,
     lambda: names(f"new.{DOMAIN}" in zones(), f"old.{DOMAIN}" in zones()))


def rec(name, zid, ttl=300):
    return {"hostedZoneID": zid, "name": name, "recordType": "A", "ttl": ttl, "resourceRecords": [{"value": "10.0.0.1"}]}


o = obj("route53", "RecordSet", "rs-ttl", rec("ttl", ZONE))
case("ttl", "in-place", o, {"ttl": 600}, 600, lambda: records(ZONE)[f"ttl.parent.{DOMAIN}"]["TTL"])
o = obj("route53", "RecordSet", "rs-zone", rec("zoned", ZONE))
case("hostedZoneID", "create-only", o, {"hostedZoneID": ZONE2}, {"new": True, "old": False},
     lambda: names(f"zoned.parent2.{DOMAIN}" in records(ZONE2), f"zoned.parent.{DOMAIN}" in records(ZONE)))
o = obj("route53", "RecordSet", "rs-name", rec("oldrec", ZONE))
case("name", "name", o, {"name": "newrec"}, RENAMED,
     lambda: names(f"newrec.parent.{DOMAIN}" in records(ZONE), f"oldrec.parent.{DOMAIN}" in records(ZONE)))

# IAM
o = obj("iam", "Role", "role-desc", {"name": n("role-desc"), "description": "a", "assumeRolePolicyDocument": TRUST})
case("description", "in-place", o, {"description": "b"}, "b", lambda: role(n("role-desc")).get("Description"))
o = obj("iam", "Role", "role-path", {"name": n("role-path"), "path": IAM_PATH + "a/", "assumeRolePolicyDocument": TRUST})
case("path", "create-only", o, {"path": IAM_PATH + "b/"}, IAM_PATH + "b/",
     lambda: role(n("role-path"))["Path"])
o = obj("iam", "Role", "role-name", {"name": n("role-name-old"), "assumeRolePolicyDocument": TRUST})
case("name", "name", o, {"name": n("role-name-new")}, RENAMED,
     lambda: names(exists(lambda: role(n("role-name-new"))), exists(lambda: role(n("role-name-old")))))
o = obj("iam", "Policy", "pol-doc", {"name": n("pol-doc"), "policyDocument": doc("s3:GetObject")})


def action():
    p = policy(n("pol-doc"))
    d = client("iam").get_policy_version(PolicyArn=p["Arn"], VersionId=p["DefaultVersionId"])["PolicyVersion"]["Document"]
    return d["Statement"][0]["Action"]


case("policyDocument", "in-place", o, {"policyDocument": doc("s3:PutObject")}, "s3:PutObject", action)
o = obj("iam", "Policy", "pol-desc", {"name": n("pol-desc"), "description": "a", "policyDocument": doc("s3:GetObject")})
case("description", "create-only", o, {"description": "b"}, "b", lambda: policy(n("pol-desc")).get("Description"))
o = obj("iam", "Policy", "pol-name", {"name": n("pol-name-old"), "policyDocument": doc("s3:GetObject")})
case("name", "name", o, {"name": n("pol-name-new")}, RENAMED,
     lambda: names(exists(lambda: policy(n("pol-name-new"))), exists(lambda: policy(n("pol-name-old")))))

# KMS
kmsmeta = lambda o: client("kms").describe_key(KeyId=status(o, "keyID"))["KeyMetadata"]
o = obj("kms", "Key", "key-desc", {"description": "a"})
case("description", "in-place", o, {"description": "b"}, "b", lambda o=o: kmsmeta(o)["Description"])
o = obj("kms", "Key", "key-spec", {"description": "s", "keySpec": "SYMMETRIC_DEFAULT", "keyUsage": "ENCRYPT_DECRYPT"})
case("keySpec (AWS: fixed; not in CloudFormation's list)", "create-only", o, {"keySpec": "RSA_2048"}, "RSA_2048",
     lambda o=o: kmsmeta(o)["KeySpec"])

# S3
o = obj("s3", "Bucket", "bkt-tag", {"name": BUCKET + "bkt-tag", "tagging": {"tagSet": [{"key": "env", "value": "a"}]}})
case("tagging", "in-place", o, {"tagging": {"tagSet": [{"key": "env", "value": "b"}]}}, ["b"],
     lambda: [t["Value"] for t in client("s3").get_bucket_tagging(Bucket=BUCKET + "bkt-tag")["TagSet"] if t["Key"] == "env"])
o = obj("s3", "Bucket", "bkt-name", {"name": BUCKET + "bkt-old"})
case("name", "name", o, {"name": BUCKET + "bkt-new"}, RENAMED,
     lambda: names(exists(lambda: client("s3").head_bucket(Bucket=BUCKET + "bkt-new")),
                   exists(lambda: client("s3").head_bucket(Bucket=BUCKET + "bkt-old"))))


# RDS
def inst(ident, **more):
    spec = {"dbInstanceIdentifier": ident, "engine": "mysql", "dbInstanceClass": "db.t3.micro",
            "allocatedStorage": 20, "storageEncrypted": False, "masterUsername": "admin",
            "masterUserPassword": {"name": "db-pass", "key": "password"}}
    spec.update(more)
    if LIVE:
        spec.update(dbSubnetGroupName=n("dbsg-parent"), publiclyAccessible=False)
    return spec


o = obj("rds", "DBInstance", "db-size", inst(n("db-size")))
case("allocatedStorage", "in-place", o, {"allocatedStorage": 30}, 30, lambda: db(n("db-size"))["AllocatedStorage"])
o = obj("rds", "DBInstance", "db-enc", inst(n("db-enc")))
case("storageEncrypted", "create-only", o, {"storageEncrypted": True}, True, lambda: db(n("db-enc"))["StorageEncrypted"])
o = obj("rds", "DBInstance", "db-name", inst(n("db-name-old")))
case("dbInstanceIdentifier", "name", o, {"dbInstanceIdentifier": n("db-name-new")}, RENAMED,
     lambda: names(exists(lambda: db(n("db-name-new"))), exists(lambda: db(n("db-name-old")))))


def group(name):
    return {"name": n(name), "description": "a", "subnetIDs": [SN_A, SN_B]}


o = obj("rds", "DBSubnetGroup", "dbsg-desc", group("dbsg-desc"))
case("description", "in-place", o, {"description": "b"}, "b", lambda: dbsg(n("dbsg-desc"))["DBSubnetGroupDescription"])
o = obj("rds", "DBSubnetGroup", "dbsg-name", group("dbsg-old"))
case("name", "name", o, {"name": n("dbsg-new")}, RENAMED,
     lambda: names(exists(lambda: dbsg(n("dbsg-new"))), exists(lambda: dbsg(n("dbsg-old")))))


# EKS
def eks(name):
    return {"name": n(name), "roleARN": ROLE_A, "resourcesVPCConfig": {"subnetIDs": [SN_A, SN_B]}}


# Not on a live run: EKS makes a log group that outlives the cluster, and the
# live-test role cannot delete it (docs/plan.md question 32).
o = obj("eks", "Cluster", "eks-log", eks("eks-log"))
if not LIVE:
    case("logging", "in-place", o, {"logging": {"clusterLogging": [{"enabled": True, "types": ["api"]}]}}, True,
         lambda: any(l["enabled"] and "api" in l["types"] for l in cluster(n("eks-log"))["logging"]["clusterLogging"]),
         revert={"logging": {"clusterLogging": [{"enabled": False, "types": ["api"]}]}})
o = obj("eks", "Cluster", "eks-role", eks("eks-role"))
case("roleARN", "create-only", o, {"roleARN": ROLE_B}, ROLE_B, lambda: cluster(n("eks-role"))["roleArn"])
o = obj("eks", "Cluster", "eks-name", eks("eks-name-old"))
case("name", "name", o, {"name": n("eks-name-new")}, RENAMED,
     lambda: names(exists(lambda: cluster(n("eks-name-new"))), exists(lambda: cluster(n("eks-name-old")))))

# ---------------------------------------------------------------- run
for c in CASES:
    apply(c["o"])
# A name written in mixed case: AWS lower-cases it and the controller writes
# that back into the spec, which the create-only rule would refuse.
mixed = obj("rds", "DBInstance", "db-mixed", inst(n("Matrix-Mixed-Case")))
apply(mixed)
not_ready = wait([c["o"] for c in CASES] + [mixed])
mixed_says = (f"mixed-case identifier `{n('Matrix-Mixed-Case')}`: {says(mixed)}; spec holds "
              f"`{get(mixed).get('spec', {}).get('dbInstanceIdentifier')}`")
print(mixed_says)
for c in CASES:
    c["synced"] = c["o"] not in not_ready
    c["before"] = c["read"]()


def patch(c, spec):
    code, out = kubectl("patch", res(c["o"]), c["o"]["name"], "--type=merge", "-p", json.dumps({"spec": spec}))
    return "accepted" if code == 0 else "refused: " + out.split("is invalid:")[-1].strip()[:200]


def record(c):
    c_ = c["read"]()
    return c_, says(c["o"]), ready(c["o"])


for c in CASES:
    c["admission"] = patch(c, c["change"])
time.sleep(SETTLE)
for c in CASES:
    c["after"], c["says"], c["ready"] = record(c)
for c in CASES:
    c["revert_admission"] = patch(c, c["back"])
time.sleep(SETTLE)
for c in CASES:
    c["reverted"], c["revert_says"], _ = record(c)


def outcome(c):
    # moto's ModifyDBSubnetGroup removes the group (moto/rds/models.py).
    if RDS_ON_MOTO and c["o"]["name"] == "dbsg-desc" and c["admission"] == "accepted":
        return "untrusted: moto loses the subnet group on modify"
    if c["admission"] != "accepted":
        return "refused at admission"
    if str(c["before"]).startswith("error"):
        return f"not tested on {TARGET}" if FAKE else "could not read the cloud"
    never = "" if c["synced"] else " (object never Ready" + (f" on {TARGET}" if FAKE else "") + ")"
    if c["after"] == c["want"]:
        return "applied" + (never or ("" if c["ready"] else ", not Ready"))
    if c["cls"] == "name" and c["after"] == {"new": True, "old": True}:
        return ("**new resource made, old one left behind, Ready**" if c["ready"]
                else "new resource made, old one left behind, not Ready")
    return "**silent false success**" if c["ready"] else "not applied, reported" + never


def fmt(v):
    return json.dumps(v, default=str, sort_keys=True).replace("|", "\\|")


with open(OUT, "w") as f:
    f.write("| Kind | Class | Change | Admission | Object after | Cloud before → after | Outcome | After revert |\n")
    f.write("| --- | --- | --- | --- | --- | --- | --- | --- |\n")
    for c in CASES:
        adm = c["admission"].replace("|", "\\|")
        back = c["revert_says"] if c["admission"] == "accepted" else "-"
        f.write(f"| {c['o']['kind']} | {c['cls']} | `{c['label']}` | {adm} | {c['says']} | "
                f"`{fmt(c['before'])}` → `{fmt(c['after'])}` | {outcome(c)} | {back}, cloud `{fmt(c['reverted'])}` |\n")
with open(OUT, "a") as f:
    f.write(f"\n{mixed_says}\n")
print(open(OUT).read())

if POLICY:
    wrong = [f"{c['o']['name']}: want a refusal naming spec.{REFUSED_BY_POLICY[c['o']['name']]}, got: {c['admission']}"
             for c in CASES if c["o"]["name"] in REFUSED_BY_POLICY
             and not (c["admission"].startswith("refused") and f"spec.{REFUSED_BY_POLICY[c['o']['name']]}" in c["admission"])]
    if mixed in not_ready:
        wrong.append("db-mixed: never Ready with the policy installed")
    wrong += [f"{c['o']['name']}: in-place change refused: {c['admission']}"
              for c in CASES if c["cls"] == "in-place" and c["admission"] != "accepted"
              and c["o"]["name"] != "key-desc"]  # ACK's own CRD refuses that one
    print("\n".join(f"MISMATCH: {w}" for w in wrong) or "policy: every case the patches closed is refused at admission")
    sys.exit(1 if wrong else 0)

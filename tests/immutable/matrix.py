# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
"""The mutation matrix's cases and runner (tests/immutable/matrix.sh).

    matrix.py KUBECONFIG OUT ONLY SETTLE POLICY

Every case has its own object. All objects are made, then every change is
applied at once, recorded after SETTLE seconds, reverted and recorded again.
"""

import json
import subprocess
import sys
import time

import boto3

KUBECONFIG, OUT, ONLY = sys.argv[1], sys.argv[2], sys.argv[3]
SETTLE = int(sys.argv[4])
POLICY = sys.argv[5] == "1"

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


def client(service):
    return boto3.client(service)


GROUP = {"ec2": "ec2", "iam": "iam", "kms": "kms", "rds": "rds", "s3": "s3",
         "route53": "route53", "eks": "eks"}


def res(obj):
    return f"{obj['kind'].lower()}.{GROUP[obj['svc']]}.services.k8s.aws"


def obj(svc, kind, name, spec):
    return {"svc": svc, "kind": kind, "name": name, "spec": spec}


def apply(o):
    doc = {"apiVersion": f"{o['svc']}.services.k8s.aws/v1alpha1", "kind": o["kind"],
           "metadata": {"name": o["name"]}, "spec": o["spec"]}
    code, out = kubectl("apply", "-f", "-", stdin=json.dumps(doc))
    if code:
        print(f"APPLY FAILED {o['kind']}/{o['name']}: {out}")


def get(o):
    code, out = kubectl("get", res(o), o["name"], "-o", "json")
    return json.loads(out) if code == 0 else {}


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


def wait(objects, seconds=420):
    end = time.time() + seconds
    pending = list(objects)
    while pending and time.time() < end:
        pending = [o for o in pending if not ready(o)]
        time.sleep(5)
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
vpc2 = obj("ec2", "VPC", "p-vpc2", {"cidrBlocks": ["10.61.0.0/16"]})
apply(vpc)
apply(vpc2)
wait([vpc, vpc2])
VPC, VPC2 = status(vpc, "vpcID"), status(vpc2, "vpcID")

sn_a = obj("ec2", "Subnet", "p-a", {"cidrBlock": "10.60.1.0/24", "availabilityZone": "us-west-2a", "vpcID": VPC})
sn_b = obj("ec2", "Subnet", "p-b", {"cidrBlock": "10.60.2.0/24", "availabilityZone": "us-west-2b", "vpcID": VPC})
igw = obj("ec2", "InternetGateway", "p-igw", {"vpc": VPC})
eip = obj("ec2", "ElasticIPAddress", "p-eip", {"tags": [{"key": "a", "value": "b"}]})
zone = obj("route53", "HostedZone", "p-zone", {"name": "parent.matrix.test"})
zone2 = obj("route53", "HostedZone", "p-zone2", {"name": "parent2.matrix.test"})
role_a = obj("iam", "Role", "p-role-a", {"name": "matrix-eks-a", "assumeRolePolicyDocument": TRUST})
role_b = obj("iam", "Role", "p-role-b", {"name": "matrix-eks-b", "assumeRolePolicyDocument": TRUST})
parents = [sn_a, sn_b, igw, eip, zone, zone2, role_a, role_b]
for o in parents:
    apply(o)
wait(parents)
SN_A, SN_B = status(sn_a, "subnetID"), status(sn_b, "subnetID")
IGW, EIP = status(igw, "internetGatewayID"), status(eip, "allocationID")
ZONE, ZONE2 = [(status(z, "id") or "").split("/")[-1] for z in (zone, zone2)]
ROLE_A, ROLE_B = [status(r, "ackResourceMetadata", "arn") for r in (role_a, role_b)]
kubectl("create", "secret", "generic", "db-pass", "--from-literal=password=fake-password-123")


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


def dbsg(n):
    return client("rds").describe_db_subnet_groups(DBSubnetGroupName=n)["DBSubnetGroups"][0]


def role(n):
    return client("iam").get_role(RoleName=n)["Role"]


def policy(n):
    a = [p["Arn"] for p in client("iam").list_policies(Scope="Local")["Policies"] if p["PolicyName"] == n]
    return client("iam").get_policy(PolicyArn=a[0])["Policy"]


def cluster(n):
    return client("eks").describe_cluster(name=n)["cluster"]


# ---------------------------------------------------------------- cases
CASES = []


def case(label, cls, o, change, want, read, revert=None):
    """change is a spec merge patch; revert puts back the same keys."""
    if ONLY not in f"{o['kind']} {cls} {label}":
        return
    back = revert or {k: o["spec"].get(k) for k in change}
    CASES.append({"label": label, "cls": cls, "o": o, "change": change, "back": back,
                  "want": want, "read": lambda: cloud(read)})


# EC2
o = obj("ec2", "VPC", "vpc-tag", {"cidrBlocks": ["10.62.0.0/16"], "tags": [{"key": "env", "value": "a"}]})
case("tags", "in-place", o, {"tags": [{"key": "env", "value": "b"}]}, "b",
     lambda o=o: {t["Key"]: t["Value"] for t in ec2_one("describe_vpcs", "Vpcs", "VpcIds", status(o, "vpcID"))["Tags"]}.get("env"))
o = obj("ec2", "VPC", "vpc-cidr", {"cidrBlocks": ["10.63.0.0/16"]})
case("cidrBlocks (primary)", "create-only", o, {"cidrBlocks": ["10.64.0.0/16"]}, "10.64.0.0/16",
     lambda o=o: ec2_one("describe_vpcs", "Vpcs", "VpcIds", status(o, "vpcID"))["CidrBlock"])
o = obj("ec2", "VPC", "vpc-tenancy", {"cidrBlocks": ["10.65.0.0/16"], "instanceTenancy": "default"})
case("instanceTenancy (conditional)", "create-only", o, {"instanceTenancy": "dedicated"}, "dedicated",
     lambda o=o: ec2_one("describe_vpcs", "Vpcs", "VpcIds", status(o, "vpcID"))["InstanceTenancy"])
o = obj("ec2", "Subnet", "sn-ip", {"cidrBlock": "10.60.10.0/24", "availabilityZone": "us-west-2a", "vpcID": VPC, "mapPublicIPOnLaunch": False})
case("mapPublicIPOnLaunch", "in-place", o, {"mapPublicIPOnLaunch": True}, True, lambda o=o: subnet(o)["MapPublicIpOnLaunch"])
o = obj("ec2", "Subnet", "sn-cidr", {"cidrBlock": "10.60.11.0/24", "availabilityZone": "us-west-2a", "vpcID": VPC})
case("cidrBlock", "create-only", o, {"cidrBlock": "10.60.12.0/24"}, "10.60.12.0/24", lambda o=o: subnet(o)["CidrBlock"])
o = obj("ec2", "Subnet", "sn-az", {"cidrBlock": "10.60.13.0/24", "availabilityZone": "us-west-2a", "vpcID": VPC})
case("availabilityZone", "create-only", o, {"availabilityZone": "us-west-2b"}, "us-west-2b",
     lambda o=o: subnet(o)["AvailabilityZone"])
rule = lambda port: [{"ipProtocol": "tcp", "fromPort": port, "toPort": port, "ipRanges": [{"cidrIP": "10.0.0.0/8"}]}]
o = obj("ec2", "SecurityGroup", "sg-rules", {"name": "sg-rules", "description": "d", "vpcID": VPC, "ingressRules": rule(443)})
case("ingressRules", "in-place", o, {"ingressRules": rule(8443)}, [8443],
     lambda o=o: [p["FromPort"] for p in sg(o)["IpPermissions"]])
o = obj("ec2", "SecurityGroup", "sg-vpc", {"name": "sg-vpc", "description": "d", "vpcID": VPC})
case("vpcID", "create-only", o, {"vpcID": VPC2}, VPC2, lambda o=o: sg(o)["VpcId"])
o = obj("ec2", "SecurityGroup", "sg-name", {"name": "sg-name-old", "description": "d", "vpcID": VPC})
sgn = lambda n: bool(client("ec2").describe_security_groups(Filters=[{"Name": "group-name", "Values": [n]}])["SecurityGroups"])
case("name", "name", o, {"name": "sg-name-new"}, RENAMED, lambda: names(sgn("sg-name-new"), sgn("sg-name-old")))
route = [{"destinationCIDRBlock": "0.0.0.0/0", "gatewayID": IGW}]
o = obj("ec2", "RouteTable", "rt-routes", {"vpcID": VPC, "routes": []})
case("routes", "in-place", o, {"routes": route}, True,
     lambda o=o: any(r.get("GatewayId") == IGW for r in rtb(o)["Routes"]), revert={"routes": []})
o = obj("ec2", "RouteTable", "rt-vpc", {"vpcID": VPC})
case("vpcID", "create-only", o, {"vpcID": VPC2}, VPC2, lambda o=o: rtb(o)["VpcId"])
# By reference: the ID never lands in the spec, so a rule on `vpcID` cannot see it.
o = obj("ec2", "RouteTable", "rt-ref", {"vpcRef": {"from": {"name": "p-vpc"}}})
case("vpcRef", "create-only", o, {"vpcRef": {"from": {"name": "p-vpc2"}}}, VPC2, lambda o=o: rtb(o)["VpcId"])
o = obj("ec2", "NATGateway", "nat-tag", {"subnetID": SN_A, "allocationID": EIP, "tags": [{"key": "env", "value": "a"}]})
case("tags", "in-place", o, {"tags": [{"key": "env", "value": "b"}]}, "b",
     lambda o=o: {t["Key"]: t["Value"] for t in nat(o)["Tags"]}.get("env"))
o = obj("ec2", "NATGateway", "nat-subnet", {"subnetID": SN_A, "connectivityType": "private"})
case("subnetID", "create-only", o, {"subnetID": SN_B}, SN_B, lambda o=o: nat(o)["SubnetId"])

# Route 53
o = obj("route53", "HostedZone", "hz-comment", {"name": "comment.matrix.test", "hostedZoneConfig": {"comment": "a"}})
case("hostedZoneConfig.comment", "in-place", o, {"hostedZoneConfig": {"comment": "b"}}, "b",
     lambda: zones()["comment.matrix.test"]["Config"].get("Comment"))
o = obj("route53", "HostedZone", "hz-name", {"name": "old.matrix.test"})
case("name", "name", o, {"name": "new.matrix.test"}, RENAMED,
     lambda: names("new.matrix.test" in zones(), "old.matrix.test" in zones()))


def rec(name, zid, ttl=300):
    return {"hostedZoneID": zid, "name": name, "recordType": "A", "ttl": ttl, "resourceRecords": [{"value": "10.0.0.1"}]}


o = obj("route53", "RecordSet", "rs-ttl", rec("ttl", ZONE))
case("ttl", "in-place", o, {"ttl": 600}, 600, lambda: records(ZONE)["ttl.parent.matrix.test"]["TTL"])
o = obj("route53", "RecordSet", "rs-zone", rec("zoned", ZONE))
case("hostedZoneID", "create-only", o, {"hostedZoneID": ZONE2}, {"new": True, "old": False},
     lambda: names("zoned.parent2.matrix.test" in records(ZONE2), "zoned.parent.matrix.test" in records(ZONE)))
o = obj("route53", "RecordSet", "rs-name", rec("oldrec", ZONE))
case("name", "name", o, {"name": "newrec"}, RENAMED,
     lambda: names("newrec.parent.matrix.test" in records(ZONE), "oldrec.parent.matrix.test" in records(ZONE)))

# IAM
o = obj("iam", "Role", "role-desc", {"name": "role-desc", "description": "a", "assumeRolePolicyDocument": TRUST})
case("description", "in-place", o, {"description": "b"}, "b", lambda: role("role-desc").get("Description"))
o = obj("iam", "Role", "role-path", {"name": "role-path", "path": "/a/", "assumeRolePolicyDocument": TRUST})
case("path", "create-only", o, {"path": "/b/"}, "/b/", lambda: role("role-path")["Path"])
o = obj("iam", "Role", "role-name", {"name": "role-name-old", "assumeRolePolicyDocument": TRUST})
case("name", "name", o, {"name": "role-name-new"}, RENAMED,
     lambda: names(exists(lambda: role("role-name-new")), exists(lambda: role("role-name-old"))))
o = obj("iam", "Policy", "pol-doc", {"name": "pol-doc", "policyDocument": doc("s3:GetObject")})


def action():
    p = policy("pol-doc")
    d = client("iam").get_policy_version(PolicyArn=p["Arn"], VersionId=p["DefaultVersionId"])["PolicyVersion"]["Document"]
    return d["Statement"][0]["Action"]


case("policyDocument", "in-place", o, {"policyDocument": doc("s3:PutObject")}, "s3:PutObject", action)
o = obj("iam", "Policy", "pol-desc", {"name": "pol-desc", "description": "a", "policyDocument": doc("s3:GetObject")})
case("description", "create-only", o, {"description": "b"}, "b", lambda: policy("pol-desc").get("Description"))
o = obj("iam", "Policy", "pol-name", {"name": "pol-name-old", "policyDocument": doc("s3:GetObject")})
case("name", "name", o, {"name": "pol-name-new"}, RENAMED,
     lambda: names(exists(lambda: policy("pol-name-new")), exists(lambda: policy("pol-name-old"))))

# KMS
kmsmeta = lambda o: client("kms").describe_key(KeyId=status(o, "keyID"))["KeyMetadata"]
o = obj("kms", "Key", "key-desc", {"description": "a"})
case("description", "in-place", o, {"description": "b"}, "b", lambda o=o: kmsmeta(o)["Description"])
o = obj("kms", "Key", "key-spec", {"description": "s", "keySpec": "SYMMETRIC_DEFAULT", "keyUsage": "ENCRYPT_DECRYPT"})
case("keySpec (AWS: fixed; not in CloudFormation's list)", "create-only", o, {"keySpec": "RSA_2048"}, "RSA_2048",
     lambda o=o: kmsmeta(o)["KeySpec"])

# S3
o = obj("s3", "Bucket", "bkt-tag", {"name": "matrix-bkt-tag", "tagging": {"tagSet": [{"key": "env", "value": "a"}]}})
case("tagging", "in-place", o, {"tagging": {"tagSet": [{"key": "env", "value": "b"}]}}, ["b"],
     lambda: [t["Value"] for t in client("s3").get_bucket_tagging(Bucket="matrix-bkt-tag")["TagSet"] if t["Key"] == "env"])
o = obj("s3", "Bucket", "bkt-name", {"name": "matrix-bkt-old"})
case("name", "name", o, {"name": "matrix-bkt-new"}, RENAMED,
     lambda: names(exists(lambda: client("s3").head_bucket(Bucket="matrix-bkt-new")),
                   exists(lambda: client("s3").head_bucket(Bucket="matrix-bkt-old"))))


# RDS
def inst(ident, **more):
    spec = {"dbInstanceIdentifier": ident, "engine": "mysql", "dbInstanceClass": "db.t3.micro",
            "allocatedStorage": 20, "storageEncrypted": False, "masterUsername": "admin",
            "masterUserPassword": {"name": "db-pass", "key": "password"}}
    spec.update(more)
    return spec


o = obj("rds", "DBInstance", "db-size", inst("db-size"))
case("allocatedStorage", "in-place", o, {"allocatedStorage": 30}, 30, lambda: db("db-size")["AllocatedStorage"])
o = obj("rds", "DBInstance", "db-enc", inst("db-enc"))
case("storageEncrypted", "create-only", o, {"storageEncrypted": True}, True, lambda: db("db-enc")["StorageEncrypted"])
o = obj("rds", "DBInstance", "db-name", inst("db-name-old"))
case("dbInstanceIdentifier", "name", o, {"dbInstanceIdentifier": "db-name-new"}, RENAMED,
     lambda: names(exists(lambda: db("db-name-new")), exists(lambda: db("db-name-old"))))


def group(name):
    return {"name": name, "description": "a", "subnetIDs": [SN_A, SN_B]}


o = obj("rds", "DBSubnetGroup", "dbsg-desc", group("dbsg-desc"))
case("description", "in-place", o, {"description": "b"}, "b", lambda: dbsg("dbsg-desc")["DBSubnetGroupDescription"])
o = obj("rds", "DBSubnetGroup", "dbsg-name", group("dbsg-old"))
case("name", "name", o, {"name": "dbsg-new"}, RENAMED,
     lambda: names(exists(lambda: dbsg("dbsg-new")), exists(lambda: dbsg("dbsg-old"))))


# EKS
def eks(name):
    return {"name": name, "roleARN": ROLE_A, "resourcesVPCConfig": {"subnetIDs": [SN_A, SN_B]}}


o = obj("eks", "Cluster", "eks-log", eks("eks-log"))
case("logging", "in-place", o, {"logging": {"clusterLogging": [{"enabled": True, "types": ["api"]}]}}, True,
     lambda: any(l["enabled"] and "api" in l["types"] for l in cluster("eks-log")["logging"]["clusterLogging"]),
     revert={"logging": {"clusterLogging": [{"enabled": False, "types": ["api"]}]}})
o = obj("eks", "Cluster", "eks-role", eks("eks-role"))
case("roleARN", "create-only", o, {"roleARN": ROLE_B}, ROLE_B, lambda: cluster("eks-role")["roleArn"])
o = obj("eks", "Cluster", "eks-name", eks("eks-name-old"))
case("name", "name", o, {"name": "eks-name-new"}, RENAMED,
     lambda: names(exists(lambda: cluster("eks-name-new")), exists(lambda: cluster("eks-name-old"))))

# ---------------------------------------------------------------- run
for c in CASES:
    apply(c["o"])
# A name written in mixed case: AWS lower-cases it and the controller writes
# that back into the spec, which the create-only rule would refuse.
mixed = obj("rds", "DBInstance", "db-mixed", inst("Matrix-Mixed-Case"))
apply(mixed)
not_ready = wait([c["o"] for c in CASES] + [mixed])
mixed_says = (f"mixed-case identifier `Matrix-Mixed-Case`: {says(mixed)}; spec holds "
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
    if c["o"]["name"] == "dbsg-desc" and c["admission"] == "accepted":
        return "untrusted: moto loses the subnet group on modify"
    if c["admission"] != "accepted":
        return "refused at admission"
    if str(c["before"]).startswith("error"):
        return "not tested on moto"
    never = "" if c["synced"] else " (object never Ready on moto)"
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

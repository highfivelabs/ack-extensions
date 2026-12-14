// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package ssh_public_key

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strings"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	ackerr "github.com/aws-controllers-k8s/runtime/pkg/errors"
	ackfeaturegate "github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	ackrt "github.com/aws-controllers-k8s/runtime/pkg/runtime"
	ackrtlog "github.com/aws-controllers-k8s/runtime/pkg/runtime/log"
	"github.com/aws/aws-sdk-go-v2/aws"
	svcsdk "github.com/aws/aws-sdk-go-v2/service/iam"
	svcsdktypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	smithy "github.com/aws/smithy-go"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/highfivelabs/ack-extensions/pkg/reconcilepolicy"
	svcapitypes "github.com/highfivelabs/ack-extensions/services/iam/apis/v1alpha1"
)

// The fault IAM returns when the user or the key does not exist.
const noSuchEntity = "NoSuchEntity"

// statusActive is IAM's default for an uploaded key.
const statusActive = "Active"

func isAPIError(err error, codes ...string) bool {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	for _, c := range codes {
		if apiErr.ErrorCode() == c {
			return true
		}
	}
	return false
}

// keyID is the uploaded key's ID, known only once it is uploaded.
func keyID(ko *svcapitypes.SSHPublicKey) string {
	return aws.ToString(ko.Status.SSHPublicKeyID)
}

// wantStatus is the spec's status, Active when unset.
func wantStatus(ko *svcapitypes.SSHPublicKey) string {
	if s := aws.ToString(ko.Spec.Status); s != "" {
		return s
	}
	return statusActive
}

func setObserved(ko *svcapitypes.SSHPublicKey, k *svcsdktypes.SSHPublicKey) {
	ko.Status.SSHPublicKeyID = k.SSHPublicKeyId
	ko.Status.Fingerprint = k.Fingerprint
	ko.Status.UploadDate = nil
	if k.UploadDate != nil {
		t := metav1.NewTime(*k.UploadDate)
		ko.Status.UploadDate = &t
	}
}

func (rm *resourceManager) getKey(ctx context.Context, user, id *string) (*svcsdktypes.SSHPublicKey, error) {
	resp, err := rm.sdkapi.GetSSHPublicKey(ctx, &svcsdk.GetSSHPublicKeyInput{
		UserName: user, SSHPublicKeyId: id, Encoding: svcsdktypes.EncodingTypeSsh,
	})
	rm.metrics.RecordAPICall("READ_ONE", "GetSSHPublicKey", err)
	if isAPIError(err, noSuchEntity) {
		return nil, ackerr.NotFound
	}
	if err != nil {
		return nil, err
	}
	if resp.SSHPublicKey == nil {
		return nil, ackerr.NotFound
	}
	return resp.SSHPublicKey, nil
}

// keyMaterial normalizes the OpenSSH and PEM formats IAM accepts to the
// OpenSSH key without its optional comment.
func keyMaterial(body string) string {
	if block, _ := pem.Decode([]byte(body)); block != nil {
		var key *rsa.PublicKey
		switch block.Type {
		case "RSA PUBLIC KEY":
			key, _ = x509.ParsePKCS1PublicKey(block.Bytes)
		case "PUBLIC KEY":
			publicKey, _ := x509.ParsePKIXPublicKey(block.Bytes)
			key, _ = publicKey.(*rsa.PublicKey)
		}
		if key == nil {
			return ""
		}
		return openSSHMaterial(key)
	}
	fields := strings.Fields(body)
	if len(fields) < 2 || fields[0] != "ssh-rsa" {
		return ""
	}
	return fields[0] + " " + strings.TrimRight(fields[1], "=")
}

// The SSH RSA blob contains a string and two positive mpints, each
// prefixed by its length (RFC 4251 section 5 and RFC 4253 section 6.6).
func openSSHMaterial(key *rsa.PublicKey) string {
	var blob []byte
	algorithm := []byte("ssh-rsa")
	blob = binary.BigEndian.AppendUint32(blob, uint32(len(algorithm)))
	blob = append(blob, algorithm...)
	for _, n := range []*big.Int{big.NewInt(int64(key.E)), key.N} {
		value := n.Bytes()
		if len(value) > 0 && value[0]&0x80 != 0 {
			value = append([]byte{0}, value...)
		}
		blob = binary.BigEndian.AppendUint32(blob, uint32(len(value)))
		blob = append(blob, value...)
	}
	return "ssh-rsa " + base64.RawStdEncoding.EncodeToString(blob)
}

func (rm *resourceManager) findKeyByBody(ctx context.Context, r *resource) (*svcsdktypes.SSHPublicKey, error) {
	want := keyMaterial(aws.ToString(r.ko.Spec.SSHPublicKeyBody))
	if want == "" {
		return nil, ackerr.NotFound
	}
	user := r.ko.Spec.UserName
	pages := svcsdk.NewListSSHPublicKeysPaginator(rm.sdkapi, &svcsdk.ListSSHPublicKeysInput{UserName: user})
	var match *svcsdktypes.SSHPublicKey
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		rm.metrics.RecordAPICall("READ_MANY", "ListSSHPublicKeys", err)
		if isAPIError(err, noSuchEntity) {
			return nil, ackerr.NotFound
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range page.SSHPublicKeys {
			key, err := rm.getKey(ctx, user, entry.SSHPublicKeyId)
			if errors.Is(err, ackerr.NotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if keyMaterial(aws.ToString(key.SSHPublicKeyBody)) != want {
				continue
			}
			if match != nil && aws.ToString(match.SSHPublicKeyId) != aws.ToString(key.SSHPublicKeyId) {
				return nil, ackerr.NewTerminalError(fmt.Errorf("multiple IAM SSH public keys match; specify sshPublicKeyID in adoption-fields"))
			}
			match = key
		}
	}
	if match == nil {
		return nil, ackerr.NotFound
	}
	return match, nil
}

// sdkFind uses the saved key ID. Adoption can identify a key by its
// material. An unfinished ordinary create never claims a matching key.
func (rm *resourceManager) sdkFind(ctx context.Context, r *resource) (latest *resource, err error) {
	rlog := ackrtlog.FromContext(ctx)
	exit := rlog.Trace("rm.sdkFind")
	defer func() { exit(err) }()
	if aws.ToString(r.ko.Spec.UserName) == "" {
		return nil, ackerr.NotFound
	}
	rd := &resourceDescriptor{}
	var key *svcsdktypes.SSHPublicKey
	switch {
	case keyID(r.ko) != "":
		key, err = rm.getKey(ctx, r.ko.Spec.UserName, r.ko.Status.SSHPublicKeyID)
	case r.IsBeingDeleted():
		return nil, ackerr.NotFound
	case ackrt.IsAdopted(r),
		!rd.IsManaged(r) && reconcilepolicy.NeverCreates(rm.cfg.FeatureGates, rd, r),
		rm.cfg.FeatureGates.IsEnabled(ackfeaturegate.ResourceAdoption) && ackrt.NeedAdoption(r):
		key, err = rm.findKeyByBody(ctx, r)
	default:
		return nil, ackerr.NotFound
	}
	if err != nil {
		return nil, err
	}
	ko := r.ko.DeepCopy()
	rm.setStatusDefaults(ko)
	if ko.Spec.SSHPublicKeyBody == nil {
		// When the spec omits the body, use the key returned by IAM.
		ko.Spec.SSHPublicKeyBody = key.SSHPublicKeyBody
	}
	ko.Spec.Status = aws.String(string(key.Status))
	setObserved(ko, key)
	rm.setARN(ko)
	return &resource{ko}, nil
}

// setARN names the key. IAM has no ARN for one, so this is the IAM ARN
// form with the user and key ID appended; it is an identifier for ACK's
// metadata, never sent to AWS.
func (rm *resourceManager) setARN(ko *svcapitypes.SSHPublicKey) {
	arn := ackv1alpha1.AWSResourceName(rm.ARNFromName(fmt.Sprintf("user/%s/ssh-public-key/%s", aws.ToString(ko.Spec.UserName), keyID(ko))))
	ko.Status.ACKResourceMetadata.ARN = &arn
}

func (rm *resourceManager) setKeyStatus(ctx context.Context, ko *svcapitypes.SSHPublicKey, op string) error {
	_, err := rm.sdkapi.UpdateSSHPublicKey(ctx, &svcsdk.UpdateSSHPublicKeyInput{
		UserName:       ko.Spec.UserName,
		SSHPublicKeyId: ko.Status.SSHPublicKeyID,
		Status:         svcsdktypes.StatusType(wantStatus(ko)),
	})
	rm.metrics.RecordAPICall(op, "UpdateSSHPublicKey", err)
	return err
}

func (rm *resourceManager) sdkCreate(ctx context.Context, desired *resource) (created *resource, err error) {
	rlog := ackrtlog.FromContext(ctx)
	exit := rlog.Trace("rm.sdkCreate")
	defer func() { exit(err) }()
	if aws.ToString(desired.ko.Spec.UserName) == "" || aws.ToString(desired.ko.Spec.SSHPublicKeyBody) == "" {
		return nil, ackerr.NewTerminalError(fmt.Errorf("spec.userName (or spec.userRef) and spec.sshPublicKeyBody are required"))
	}
	resp, err := rm.sdkapi.UploadSSHPublicKey(ctx, &svcsdk.UploadSSHPublicKeyInput{
		UserName:         desired.ko.Spec.UserName,
		SSHPublicKeyBody: desired.ko.Spec.SSHPublicKeyBody,
	})
	rm.metrics.RecordAPICall("CREATE", "UploadSSHPublicKey", err)
	if err != nil {
		return nil, err
	}
	ko := desired.ko.DeepCopy()
	rm.setStatusDefaults(ko)
	setObserved(ko, resp.SSHPublicKey)
	rm.setARN(ko)
	if wantStatus(ko) != string(resp.SSHPublicKey.Status) {
		if err := rm.setKeyStatus(ctx, ko, "CREATE"); err != nil {
			return &resource{ko}, ackerr.WrapPostCreateError(err)
		}
	}
	return &resource{ko}, nil
}

// sdkUpdate sets the key Active or Inactive; the user and body are
// immutable (the CRD refuses a change).
func (rm *resourceManager) sdkUpdate(
	ctx context.Context,
	desired *resource,
	latest *resource,
	delta interface{},
) (updated *resource, err error) {
	rlog := ackrtlog.FromContext(ctx)
	exit := rlog.Trace("rm.sdkUpdate")
	defer func() { exit(err) }()
	ko := desired.ko.DeepCopy()
	ko.Status = latest.ko.Status
	if err := rm.setKeyStatus(ctx, ko, "UPDATE"); err != nil {
		return nil, err
	}
	return &resource{ko}, nil
}

// sdkDelete deletes the key. A key or user already gone is deleted.
func (rm *resourceManager) sdkDelete(ctx context.Context, r *resource) (deleted *resource, err error) {
	rlog := ackrtlog.FromContext(ctx)
	exit := rlog.Trace("rm.sdkDelete")
	defer func() { exit(err) }()
	if aws.ToString(r.ko.Spec.UserName) == "" || keyID(r.ko) == "" {
		return nil, nil
	}
	_, err = rm.sdkapi.DeleteSSHPublicKey(ctx, &svcsdk.DeleteSSHPublicKeyInput{
		UserName:       r.ko.Spec.UserName,
		SSHPublicKeyId: r.ko.Status.SSHPublicKeyID,
	})
	rm.metrics.RecordAPICall("DELETE", "DeleteSSHPublicKey", err)
	if err != nil && !isAPIError(err, noSuchEntity) {
		return nil, err
	}
	return nil, nil
}

func (rm *resourceManager) setStatusDefaults(ko *svcapitypes.SSHPublicKey) {
	if ko.Status.ACKResourceMetadata == nil {
		ko.Status.ACKResourceMetadata = &ackv1alpha1.ResourceMetadata{}
	}
	if ko.Status.ACKResourceMetadata.Region == nil {
		ko.Status.ACKResourceMetadata.Region = &rm.awsRegion
	}
	if ko.Status.ACKResourceMetadata.Partition == nil {
		ko.Status.ACKResourceMetadata.Partition = &rm.awsPartition
	}
	if ko.Status.ACKResourceMetadata.OwnerAccountID == nil {
		ko.Status.ACKResourceMetadata.OwnerAccountID = &rm.awsAccountID
	}
	if ko.Status.Conditions == nil {
		ko.Status.Conditions = []*ackv1alpha1.Condition{}
	}
}

// updateConditions sets the Terminal and Recoverable conditions as ACK's
// generated resources do (code-generator templates/pkg/resource/sdk.go.tpl)
// and leaves ACK.ResourceSynced to the runtime, which then asks IsSynced.
func (rm *resourceManager) updateConditions(r *resource, onSuccess bool, err error) (*resource, bool) {
	ko := r.ko.DeepCopy()
	rm.setStatusDefaults(ko)
	var terminalCondition, recoverableCondition, syncCondition *ackv1alpha1.Condition
	for _, condition := range ko.Status.Conditions {
		switch condition.Type {
		case ackv1alpha1.ConditionTypeTerminal:
			terminalCondition = condition
		case ackv1alpha1.ConditionTypeRecoverable:
			recoverableCondition = condition
		case ackv1alpha1.ConditionTypeResourceSynced:
			syncCondition = condition
		}
	}
	var termError *ackerr.TerminalError
	if rm.terminalAWSError(err) || errors.As(err, &termError) {
		if terminalCondition == nil {
			terminalCondition = &ackv1alpha1.Condition{Type: ackv1alpha1.ConditionTypeTerminal}
			ko.Status.Conditions = append(ko.Status.Conditions, terminalCondition)
		}
		msg := err.Error()
		if awsErr, _ := ackerr.AWSError(err); awsErr != nil {
			msg = awsErr.Error()
		}
		terminalCondition.Status = corev1.ConditionTrue
		terminalCondition.Message = &msg
	} else {
		if terminalCondition != nil {
			terminalCondition.Status = corev1.ConditionFalse
			terminalCondition.Message = nil
		}
		if err != nil {
			if recoverableCondition == nil {
				recoverableCondition = &ackv1alpha1.Condition{Type: ackv1alpha1.ConditionTypeRecoverable}
				ko.Status.Conditions = append(ko.Status.Conditions, recoverableCondition)
			}
			msg := err.Error()
			if awsErr, _ := ackerr.AWSError(err); awsErr != nil {
				msg = awsErr.Error()
			}
			recoverableCondition.Status = corev1.ConditionTrue
			recoverableCondition.Message = &msg
		} else if recoverableCondition != nil {
			recoverableCondition.Status = corev1.ConditionFalse
			recoverableCondition.Message = nil
		}
	}
	if terminalCondition != nil || recoverableCondition != nil || syncCondition != nil {
		return &resource{ko}, true
	}
	return nil, false
}

// terminalAWSError: errors no retry fixes. A user not there yet is retried
// (NoSuchEntity). A malformed or unsupported key, one already uploaded for
// the user, or a user at IAM's limit of keys needs a person.
func (rm *resourceManager) terminalAWSError(err error) bool {
	return isAPIError(err, "InvalidPublicKey", "UnrecognizedPublicKeyEncoding", "DuplicateSSHPublicKey", "LimitExceeded")
}

// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package resource

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/aws-controllers-k8s/runtime/pkg/featuregate"
	ackrt "github.com/aws-controllers-k8s/runtime/pkg/runtime"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/highfivelabs/ack-extensions/cloudcontrol/pkg/cfn"
)

// A write-only value inside a property AWS does return cannot be compared with
// anything AWS says, so status keeps a digest of what was last sent. It has
// its own field: adding these values to writeOnlyDigest would change that for
// every running object and send an update on upgrade.
//
// The digest is taken over the spec as written, never over a resolved Secret
// (writeOnlyDigest notices those), so whoever can read it can read the values
// in spec anyway. It is salted and slow (PBKDF2) so that someone who sees only
// status cannot test guesses cheaply.

const (
	digestScheme     = "pbkdf2-sha256"
	digestIterations = 600_000
)

// checked remembers whether an input matched a stored digest, so that the slow
// hash is not repeated at every resync.
var checked sync.Map

type check struct {
	stored string
	input  [sha256.Size]byte
}

func saltedDigest(input, salt []byte, iterations int) []byte {
	key, err := pbkdf2.Key(sha256.New, string(input), salt, iterations, sha256.Size)
	if err != nil {
		panic(err) // only for a key length PBKDF2 cannot make
	}
	return key
}

// pathsID names the paths a digest covers. A digest over other paths (a newer
// schema, another Secret opt-in) is recorded again rather than compared, so
// that an upgrade sends nothing.
func (m *manager) pathsID() string {
	var s []string
	for _, p := range m.nestedWriteOnlyPaths() {
		s = append(s, strings.Join(p, "/"))
	}
	slices.Sort(s)
	sum := sha256.Sum256([]byte(strings.Join(s, ",")))
	return hex.EncodeToString(sum[:4])
}

// recorded reports a stored digest that can be compared.
func (m *manager) recorded(stored string) bool {
	return strings.HasPrefix(stored, digestScheme+":"+strconv.Itoa(digestIterations)+":"+m.pathsID()+":")
}

func (m *manager) newDigest(input []byte) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt) // never fails
	d := strings.Join([]string{digestScheme, strconv.Itoa(digestIterations), m.pathsID(), hex.EncodeToString(salt),
		hex.EncodeToString(saltedDigest(input, salt, digestIterations))}, ":")
	checked.Store(check{d, sha256.Sum256(input)}, true)
	return d
}

func digestMatches(stored string, input []byte) bool {
	key := check{stored, sha256.Sum256(input)}
	if v, ok := checked.Load(key); ok {
		return v.(bool)
	}
	match := false
	// Only the count this build writes: status must not set the work done.
	if parts := strings.Split(stored, ":"); len(parts) == 5 && parts[1] == strconv.Itoa(digestIterations) {
		salt, err1 := hex.DecodeString(parts[3])
		want, err2 := hex.DecodeString(parts[4])
		match = err1 == nil && err2 == nil && subtle.ConstantTimeCompare(saltedDigest(input, salt, digestIterations), want) == 1
	}
	checked.Store(key, match)
	return match
}

// nestedWriteOnlyPaths are the write-only values inside a property AWS
// returns that an update can send and no Secret reference holds.
func (m *manager) nestedWriteOnlyPaths() [][]string {
	sets := m.s.Sets()
	secrets := map[string]bool{}
	for _, p := range m.t.SecretPaths() {
		secrets[strings.Join(p, "/")] = true
	}
	var out [][]string
	for _, ptr := range m.s.WriteOnlyProperties {
		path := strings.Split(strings.ReplaceAll(strings.TrimPrefix(ptr, "/properties/"), "/properties/", "/"), "/")
		if len(path) < 2 || sets.WriteOnly.Has(cfn.Pointer(path[0])) || sets.CreateOnly.Covers(ptr) || secrets[strings.Join(path, "/")] {
			continue
		}
		out = append(out, path)
	}
	return out
}

// nestedWriteOnlyInput is what the digest is of: every property that holds
// such a value, whole, so that a value in a list stays with its element. It
// is "{}" when the object declares none, and nil for a type without any.
func (m *manager) nestedWriteOnlyInput(r *resource) []byte {
	paths := m.nestedWriteOnlyPaths()
	if len(paths) == 0 {
		return nil
	}
	spec := runtime.DeepCopyJSON(withoutReferences(m.t, r.spec()))
	// A field whose drift is ignored holds AWS's value in the spec Update is
	// given and the declared one here: leave it out of both.
	if m.cfg.FeatureGates.IsEnabled(featuregate.IgnoreFieldDrift) {
		for _, p := range ackrt.IgnoreFieldDriftPaths(r) {
			if path, ok := strings.CutPrefix(p, "spec."); ok {
				unstructured.RemoveNestedField(spec, strings.Split(path, ".")...)
			}
		}
	}
	model := m.s.ToCFN(m.s.Root(), cfn.Normalise(spec)).(map[string]any)
	holding := map[string]any{}
	for _, p := range paths {
		if declares(model, p) {
			holding[p[0]] = model[p[0]]
		}
	}
	b, _ := json.Marshal(holding)
	return b
}

// declares reports a value at a schema path ("*" is any element).
func declares(v any, path []string) bool {
	if len(path) == 0 {
		return v != nil
	}
	switch t := v.(type) {
	case map[string]any:
		return declares(t[path[0]], path[1:])
	case []any:
		return path[0] == "*" && slices.ContainsFunc(t, func(e any) bool { return declares(e, path[1:]) })
	}
	return false
}

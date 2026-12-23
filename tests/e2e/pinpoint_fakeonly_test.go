// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	ackv1alpha1 "github.com/aws-controllers-k8s/runtime/apis/core/v1alpha1"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/pinpoint"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/highfivelabs/ack-extensions/pkg/test/harness"
	ppv1 "github.com/highfivelabs/ack-extensions/services/pinpoint/apis/v1alpha1"
)

// pinpointFake answers the calls moto has not (channels and message
// templates) and hands the others to moto. As on AWS, a channel's write
// replaces it, credentials are not returned, except GCM's and Baidu's API
// key as Credential, and what was left out comes back with its default, or,
// as for Apple's authentication method here, not at all.
type pinpointFake struct {
	mu     sync.Mutex
	bodies map[string]map[string]any // by path: the last write
	tags   map[string]map[string]any // by a template's "name/TYPE"
	writes map[string]int
	moto   http.Handler
}

func (f *pinpointFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	template := strings.HasPrefix(path, "/v1/templates/")
	templateTags := strings.HasPrefix(path, "/v1/tags/") && strings.Contains(path, ":templates/")
	if !template && !templateTags && !strings.Contains(path, "/channels/") {
		f.moto.ServeHTTP(w, r)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	body := map[string]any{}
	_ = json.NewDecoder(r.Body).Decode(&body)
	w.Header().Set("Content-Type", "application/json")
	reply := func(code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	if templateTags {
		tags := f.tags[path[strings.Index(path, ":templates/")+len(":templates/"):]]
		if r.Method == http.MethodGet {
			reply(http.StatusOK, map[string]any{"tags": tags})
			return
		}
		if r.Method == http.MethodDelete {
			for _, k := range r.URL.Query()["tagKeys"] {
				delete(tags, k)
			}
		} else {
			for k, v := range body["tags"].(map[string]any) {
				tags[k] = v
			}
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	stored, exists := f.bodies[path]
	switch r.Method {
	case http.MethodPost, http.MethodPut:
		f.writes[path]++
		f.bodies[path], stored = body, body
		if tags, ok := body["tags"].(map[string]any); ok && r.Method == http.MethodPost {
			part := strings.Split(path, "/")
			f.tags[part[3]+"/"+strings.ToUpper(part[4])] = tags
		}
	case http.MethodDelete:
		delete(f.bodies, path)
	}
	if !exists && (r.Method == http.MethodGet || r.Method == http.MethodDelete) {
		w.Header().Set("X-Amzn-ErrorType", "NotFoundException")
		reply(http.StatusNotFound, map[string]any{"Message": "Resource not found"})
		return
	}
	if template {
		name, typ := strings.Split(path, "/")[3], strings.ToUpper(strings.Split(path, "/")[4])
		arn := "arn:aws:mobiletargeting:us-east-1:123456789012:templates/" + name + "/" + typ
		if r.Method != http.MethodGet {
			reply(http.StatusCreated, map[string]any{"Arn": arn, "Message": "Accepted"})
			return
		}
		out := map[string]any{"Arn": arn, "TemplateName": name, "TemplateType": typ, "CreationDate": "d", "LastModifiedDate": "d", "Version": "1"}
		for k, v := range stored {
			out[k] = v
		}
		delete(out, "tags")
		reply(http.StatusOK, out)
		return
	}
	out := map[string]any{"ApplicationId": strings.Split(path, "/")[3], "Platform": "P", "Enabled": false, "HasCredential": true, "Version": 1}
	for _, k := range []string{"Enabled", "DefaultAuthenticationMethod", "SenderId", "ShortCode", "FromAddress", "Identity", "ConfigurationSet", "RoleArn"} {
		if v, ok := stored[k]; ok {
			out[k] = v
		}
	}
	if key, ok := stored["ApiKey"]; ok {
		out["Credential"] = key
	}
	if _, ok := out["DefaultAuthenticationMethod"]; !ok && strings.HasSuffix(path, "/gcm") {
		out["DefaultAuthenticationMethod"] = "KEY"
	}
	reply(http.StatusOK, out)
}

func (f *pinpointFake) last(path string) (map[string]any, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[path], f.writes[path]
}

// An app and its event stream on moto; its channels and a push template on
// the fake above.
func TestPinpoint(t *testing.T) {
	motoURL, err := url.Parse(harness.Moto(t))
	if err != nil {
		t.Fatal(err)
	}
	moto := httputil.NewSingleHostReverseProxy(motoURL)
	// moto 5.2.5 gives a date as a number, where the API has a string.
	date := regexp.MustCompile(`("(?:CreationDate|LastModifiedDate)": *)([0-9.]+)`)
	moto.ModifyResponse = func(r *http.Response) error {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return err
		}
		b = date.ReplaceAll(b, []byte(`$1"$2"`))
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
		r.Header.Set("Content-Length", fmt.Sprint(len(b)))
		return nil
	}
	fake := &pinpointFake{bodies: map[string]map[string]any{}, tags: map[string]map[string]any{}, writes: map[string]int{}, moto: moto}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	t.Setenv("MOTO_URL", server.URL)

	scheme := runtime.NewScheme()
	_ = ppv1.AddToScheme(scheme)
	env := harness.Start(t, "pinpoint", scheme)
	cloud := pinpoint.NewFromConfig(env.AWS)
	ctx := context.Background()

	const secretMark = "do-not-show"
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "push", Namespace: "default"}, StringData: map[string]string{}}
	for _, k := range []string{"ClientId", "ClientSecret", "Certificate", "PrivateKey", "TokenKey", "ApiKey", "SecretKey", "ServiceJson"} {
		secret.StringData[k] = secretMark + "-" + k
	}
	if err := env.Client.Create(ctx, secret); err != nil {
		t.Fatal(err)
	}
	from := func(k string) *ackv1alpha1.SecretKeyReference {
		return &ackv1alpha1.SecretKeyReference{SecretReference: corev1.SecretReference{Name: "push", Namespace: "default"}, Key: k}
	}
	meta := func(name string) metav1.ObjectMeta { return metav1.ObjectMeta{Name: name, Namespace: "default"} }
	create := func(o client.Object) {
		t.Helper()
		if err := env.Client.Create(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	conditions := func(o client.Object) []*ackv1alpha1.Condition {
		b, _ := json.Marshal(o)
		var s struct {
			Status struct {
				Conditions []*ackv1alpha1.Condition `json:"conditions"`
			} `json:"status"`
		}
		_ = json.Unmarshal(b, &s)
		return s.Status.Conditions
	}
	waitSynced := func(o client.Object) {
		t.Helper()
		harness.Eventually(t, 60*time.Second, o.GetName()+" synced", func() error {
			if err := env.Client.Get(ctx, client.ObjectKeyFromObject(o), o); err != nil {
				return err
			}
			if ok, why := synced(conditions(o)); !ok {
				return fmt.Errorf("not synced: %s", why)
			}
			return nil
		})
	}
	update := func(o client.Object, change func()) {
		t.Helper()
		harness.Eventually(t, 30*time.Second, o.GetName()+" updated", func() error {
			if err := env.Client.Get(ctx, client.ObjectKeyFromObject(o), o); err != nil {
				return err
			}
			change()
			return env.Client.Update(ctx, o)
		})
	}
	remove := func(o client.Object) {
		t.Helper()
		if err := env.Client.Delete(ctx, o); err != nil {
			t.Fatal(err)
		}
		harness.Eventually(t, 60*time.Second, o.GetName()+" gone", func() error {
			if err := env.Client.Get(ctx, client.ObjectKeyFromObject(o), o); !apierrors.IsNotFound(err) {
				return fmt.Errorf("still there: %v", err)
			}
			return nil
		})
	}

	app := &ppv1.App{ObjectMeta: meta("shop"), Spec: ppv1.AppSpec{Name: aws.String("shop"), Tags: map[string]*string{"team": aws.String("web"), "old": aws.String("1")}}}
	create(app)
	waitSynced(app)
	id := aws.ToString(app.Status.ID)
	appTags := func(want map[string]string) {
		t.Helper()
		harness.Eventually(t, 60*time.Second, "the app's tags", func() error {
			out, err := cloud.ListTagsForResource(ctx, &pinpoint.ListTagsForResourceInput{ResourceArn: (*string)(app.Status.ACKResourceMetadata.ARN)})
			if err != nil {
				return err
			}
			got := out.TagsModel.Tags
			for k, v := range want {
				if got[k] != v {
					return fmt.Errorf("tags %v", got)
				}
			}
			if _, ok := got["old"]; ok && want["old"] == "" {
				return fmt.Errorf("the tag taken out is still there: %v", got)
			}
			return nil
		})
	}
	appTags(map[string]string{"team": "web", "old": "1"})
	update(app, func() { app.Spec.Tags = map[string]*string{"team": aws.String("mobile"), "new": aws.String("")} })
	appTags(map[string]string{"team": "mobile"})

	ref := &ackv1alpha1.AWSResourceReferenceWrapper{From: &ackv1alpha1.AWSResourceReference{Name: aws.String("shop")}}
	on := aws.Bool(true)
	gcm := &ppv1.GCMChannel{ObjectMeta: meta("gcm"), Spec: ppv1.GCMChannelSpec{ApplicationRef: ref, Enabled: on, APIKey: from("ApiKey"), ServiceJSON: from("ServiceJson")}}
	sms := &ppv1.SMSChannel{ObjectMeta: meta("sms"), Spec: ppv1.SMSChannelSpec{ApplicationRef: ref, Enabled: on, SenderID: aws.String("SHOP")}}
	channels := []struct {
		platform string
		object   client.Object
		sent     []string
	}{
		{"gcm", gcm, []string{"ApiKey", "ServiceJson"}},
		{"adm", &ppv1.ADMChannel{ObjectMeta: meta("adm"), Spec: ppv1.ADMChannelSpec{ApplicationRef: ref, Enabled: on, ClientID: from("ClientId"), ClientSecret: from("ClientSecret")}}, []string{"ClientId", "ClientSecret"}},
		{"baidu", &ppv1.BaiduChannel{ObjectMeta: meta("baidu"), Spec: ppv1.BaiduChannelSpec{ApplicationRef: ref, Enabled: on, APIKey: from("ApiKey"), SecretKey: from("SecretKey")}}, []string{"ApiKey", "SecretKey"}},
		{"apns", &ppv1.APNSChannel{ObjectMeta: meta("apns"), Spec: ppv1.APNSChannelSpec{ApplicationRef: ref, Certificate: from("Certificate"), PrivateKey: from("PrivateKey")}}, []string{"Certificate", "PrivateKey"}},
		{"apns_sandbox", &ppv1.APNSSandboxChannel{ObjectMeta: meta("apns-sandbox"), Spec: ppv1.APNSSandboxChannelSpec{ApplicationRef: ref, TokenKey: from("TokenKey"), TeamID: aws.String("T"), BundleID: aws.String("B"), TokenKeyID: aws.String("K")}}, []string{"TokenKey"}},
		{"apns_voip", &ppv1.APNSVoipChannel{ObjectMeta: meta("apns-voip"), Spec: ppv1.APNSVoipChannelSpec{ApplicationRef: ref, TokenKey: from("TokenKey")}}, []string{"TokenKey"}},
		{"apns_voip_sandbox", &ppv1.APNSVoipSandboxChannel{ObjectMeta: meta("apns-voip-sandbox"), Spec: ppv1.APNSVoipSandboxChannelSpec{ApplicationRef: ref, TokenKey: from("TokenKey")}}, []string{"TokenKey"}},
		{"sms", sms, nil},
		{"voice", &ppv1.VoiceChannel{ObjectMeta: meta("voice"), Spec: ppv1.VoiceChannelSpec{ApplicationRef: ref, Enabled: on}}, nil},
		{"email", &ppv1.EmailChannel{ObjectMeta: meta("email"), Spec: ppv1.EmailChannelSpec{
			ApplicationRef: ref, FromAddress: aws.String("shop@example.com"), Identity: aws.String("arn:aws:ses:us-east-1:" + env.Account + ":identity/example.com"),
			RoleARN: aws.String("arn:aws:iam::" + env.Account + ":role/events"),
		}}, nil},
	}
	path := func(platform string) string { return "/v1/apps/" + id + "/channels/" + platform }
	for _, c := range channels {
		create(c.object)
	}
	for _, c := range channels {
		waitSynced(c.object)
		body, _ := fake.last(path(c.platform))
		for _, k := range c.sent {
			if body[k] != secretMark+"-"+k {
				t.Errorf("%s: AWS got %s %v, want the Secret's", c.platform, k, body[k])
			}
		}
		if b, _ := json.Marshal(c.object); strings.Contains(string(b), secretMark) {
			t.Errorf("%s: a credential is in the object: %s", c.platform, b)
		}
	}

	// A template, whose tags have calls of their own.
	tpl := &ppv1.PushTemplate{ObjectMeta: meta("hello"), Spec: ppv1.PushTemplateSpec{
		TemplateName: aws.String("hello"), Tags: map[string]*string{"team": aws.String("web"), "old": aws.String("1")},
		Default: &ppv1.DefaultPushNotificationTemplate{Title: aws.String("Hi"), Body: aws.String("{{Name}}"), Action: aws.String("OPEN_APP")},
	}}
	create(tpl)
	waitSynced(tpl)
	const tplPath = "/v1/templates/hello/push"
	// The other two templates may share its name.
	mail := &ppv1.EmailTemplate{ObjectMeta: meta("hello"), Spec: ppv1.EmailTemplateSpec{
		TemplateName: aws.String("hello"), Subject: aws.String("Hi"), TextPart: aws.String("Hello"), HTMLPart: aws.String("<p>Hello</p>"),
		Headers: []*ppv1.MessageHeader{{Name: aws.String("X-Shop"), Value: aws.String("1")}}, Tags: map[string]*string{"team": aws.String("mail")},
	}}
	text := &ppv1.SMSTemplate{ObjectMeta: meta("hello"), Spec: ppv1.SMSTemplateSpec{TemplateName: aws.String("hello"), Body: aws.String("Hello")}}
	create(mail)
	create(text)
	waitSynced(mail)
	waitSynced(text)

	// Nothing is sent again while nothing changes (a resync is 5 seconds).
	time.Sleep(12 * time.Second)
	for _, p := range []string{path("gcm"), path("adm"), path("apns"), path("apns_sandbox"), path("sms"), path("voice"), path("email"), tplPath, "/v1/templates/hello/email", "/v1/templates/hello/sms"} {
		if _, n := fake.last(p); n != 1 {
			t.Errorf("%s: written %d times, want once", p, n)
		}
	}

	update(tpl, func() { tpl.Spec.Tags = map[string]*string{"team": aws.String("mobile")} })
	harness.Eventually(t, 60*time.Second, "the template's tags", func() error {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if tags := fake.tags["hello/PUSH"]; tags["team"] != "mobile" || tags["old"] != nil {
			return fmt.Errorf("tags %v", tags)
		}
		if fake.tags["hello/EMAIL"]["team"] != "mail" {
			return fmt.Errorf("the email template's tags changed: %v", fake.tags)
		}
		return nil
	})
	if _, n := fake.last(tplPath); n != 1 {
		t.Errorf("a change of tags alone wrote the template %d times", n-1)
	}
	update(tpl, func() { tpl.Spec.Default.Title = aws.String("Hello") })
	harness.Eventually(t, 60*time.Second, "the template's title", func() error {
		body, _ := fake.last(tplPath)
		if d, _ := body["Default"].(map[string]any); d["Title"] != "Hello" {
			return fmt.Errorf("the template is %v", body)
		}
		return nil
	})

	update(text, func() { text.Spec.Body = aws.String("Bye") })
	update(mail, func() { mail.Spec.Subject = aws.String("Bye") })
	update(sms, func() { sms.Spec.SenderID = aws.String("STORE") })
	harness.Eventually(t, 60*time.Second, "the edits of a text, an email and the SMS channel", func() error {
		body, _ := fake.last("/v1/templates/hello/sms")
		email, _ := fake.last("/v1/templates/hello/email")
		channel, _ := fake.last(path("sms"))
		if body["Body"] != "Bye" || email["Subject"] != "Bye" || email["TextPart"] != "Hello" || channel["SenderId"] != "STORE" || channel["Enabled"] != true {
			return fmt.Errorf("they are %v, %v, %v", body, email, channel)
		}
		return nil
	})

	// An edit replaces the channel, so the credentials go with it.
	update(gcm, func() { gcm.Spec.Enabled = aws.Bool(false) })
	harness.Eventually(t, 60*time.Second, "GCM off, its credentials kept", func() error {
		body, _ := fake.last(path("gcm"))
		if body["Enabled"] != false || body["ApiKey"] == nil || body["ServiceJson"] == nil {
			return fmt.Errorf("the channel was written as enabled=%v with %d fields", body["Enabled"], len(body))
		}
		return nil
	})

	// A channel that is there already is not written over.
	twin := &ppv1.GCMChannel{ObjectMeta: meta("gcm-twin"), Spec: ppv1.GCMChannelSpec{ApplicationID: &id, Enabled: on, APIKey: from("SecretKey")}}
	_, before := fake.last(path("gcm"))
	create(twin)
	harness.Eventually(t, 60*time.Second, "the second GCM channel refused", func() error {
		if err := env.Client.Get(ctx, client.ObjectKeyFromObject(twin), twin); err != nil {
			return err
		}
		for _, c := range twin.Status.Conditions {
			if c.Type == ackv1alpha1.ConditionTypeTerminal && c.Status == corev1.ConditionTrue {
				return nil
			}
		}
		return fmt.Errorf("no terminal condition")
	})
	if _, after := fake.last(path("gcm")); after != before {
		t.Error("a channel another object owns was written over")
	}
	remove(twin)
	if body, _ := fake.last(path("gcm")); body == nil {
		t.Error("deleting the refused object deleted the channel")
	}

	stream := &ppv1.EventStream{ObjectMeta: meta("events"), Spec: ppv1.EventStreamSpec{
		ApplicationRef: ref, DestinationStreamARN: aws.String("arn:aws:kinesis:us-east-1:" + env.Account + ":stream/a"), RoleARN: aws.String("arn:aws:iam::" + env.Account + ":role/events"),
	}}
	streamTo := func(want string) {
		t.Helper()
		harness.Eventually(t, 60*time.Second, "events to "+want, func() error {
			out, err := cloud.GetEventStream(ctx, &pinpoint.GetEventStreamInput{ApplicationId: &id})
			if err != nil {
				return err
			}
			if got := aws.ToString(out.EventStream.DestinationStreamArn); !strings.HasSuffix(got, "/"+want) {
				return fmt.Errorf("they go to %s", got)
			}
			return nil
		})
	}
	create(stream)
	waitSynced(stream)
	streamTo("a")
	update(stream, func() {
		stream.Spec.DestinationStreamARN = aws.String("arn:aws:kinesis:us-east-1:" + env.Account + ":stream/b")
	})
	streamTo("b")

	remove(stream)
	remove(tpl)
	remove(mail)
	remove(text)
	for _, c := range channels {
		remove(c.object)
		if body, _ := fake.last(path(c.platform)); body != nil {
			t.Errorf("%s: the channel is left", c.platform)
		}
	}
	remove(app)
	if _, err := cloud.GetApp(ctx, &pinpoint.GetAppInput{ApplicationId: &id}); err == nil {
		t.Error("the app is left")
	}
	if strings.Contains(env.Logs(), secretMark) {
		t.Error("a credential is in the manager's log")
	}
}

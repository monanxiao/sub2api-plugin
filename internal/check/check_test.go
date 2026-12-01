package check

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

func TestSSE(t *testing.T) {
	for _, x := range []struct {
		raw, want string
		fail      bool
	}{
		{"data: {\"type\":\"response.output_text.delta\",\"delta\":\"323\"}\n\ndata: {\"type\":\"response.completed\"}\n\n", "323", false},
		{"data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"content\":[{\"type\":\"output_text\",\"text\":\"abc\"}]}]}}", "abc", false},
		{"data: [DONE]\n\n", "", true},
		{"data: {\"type\":\"response.output_text.delta\",\"delta\":\"323\"}\n\n", "", true},
		{"data: {\"type\":\"response.incomplete\"}\n\n", "", true},
		{"data: {bad}\n\n", "", true},
	} {
		got, err := ReadSSE(strings.NewReader(x.raw))
		if (err != nil) != x.fail || got != x.want {
			t.Errorf("got %q %v for %s", got, err, x.raw)
		}
	}
}
func TestFixedIdentityRequest(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-token" || r.Header.Get("Chatgpt-Account-Id") != "fixture-account" || r.Header.Get("OpenAI-Beta") != "responses=experimental" {
			t.Error("missing identity headers")
		}
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("invalid body")
		}
		if body["stream"] != true || body["store"] != false || body["model"] != "fixture-model" {
			t.Error(body)
		}
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"323\"}\n\ndata: {\"type\":\"response.completed\"}\n\n")
	}))
	defer s.Close()
	c := config.Default()
	c.Model = "fixture-model"
	client, _ := Client("")
	defer client.CloseIdleConnections()
	x, err := ProbeAt(context.Background(), client, s.URL, &pluginv1.ResolveOutboundIdentityResponse{Token: "fixture-token", Headers: map[string]*pluginv1.HeaderValues{"Chatgpt-Account-Id": {Values: []string{"fixture-account"}}}}, c, c.Questions[0])
	if err != nil || x != "323" {
		t.Fatal(x, err)
	}
}
func TestDisableAndNoCredentialRedirect(t *testing.T) {
	sched := true
	writes := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "adm_sc_fixture" {
			t.Error("bad admin key")
		}
		if r.Method == "POST" {
			var b map[string]bool
			json.NewDecoder(r.Body).Decode(&b)
			if len(b) != 1 || b["schedulable"] {
				t.Error(b)
			}
			sched = false
			writes++
			fmt.Fprint(w, `{"code":0,"data":{"id":7,"status":"active"}}`)
			return
		}
		fmt.Fprintf(w, `{"code":0,"data":{"id":7,"platform":"openai","type":"oauth","schedulable":%v}}`, sched)
	}))
	defer s.Close()
	client, _ := Client("")
	defer client.CloseIdleConnections()
	a := Admin{client, s.URL, "adm_sc_fixture"}
	if err := a.Disable(context.Background(), 7); err != nil {
		t.Fatal(err)
	}
	if sched || writes != 1 {
		t.Fatal(sched, writes)
	}
	if err := a.Disable(context.Background(), 7); err == nil {
		t.Fatal("accepted previously stopped account")
	}
	if writes != 1 {
		t.Fatal(writes)
	}
	leaked := false
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked = true }))
	defer dest.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, dest.URL, 302) }))
	defer redirect.Close()
	a.BaseURL = redirect.URL
	if _, err := a.Get(context.Background(), 7); err == nil || leaked {
		t.Fatal("followed redirect", err, leaked)
	}
}

func TestTerminalAnswerAndEmptyOutput(t *testing.T) {
	for _, x := range []struct {
		raw, want string
		fail      bool
	}{
		{"data: {\"type\":\"response.completed\"}\n\n", "", true},
		{"data: {\"type\":\"response.output_text.delta\",\"delta\":\"  \"}\n\ndata: {\"type\":\"response.completed\"}\n\n", "", true},
		{"data: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"content\":[{\"type\":\"refusal\"}]}]}}\n\n", "", true},
		{"data: {\"type\":\"response.output_text.delta\",\"delta\":\"32\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"content\":[{\"type\":\"output_text\",\"text\":\"323\"}]}]}}\n\n", "323", false},
	} {
		got, err := ReadSSE(strings.NewReader(x.raw))
		if (err != nil) != x.fail || got != x.want {
			t.Fatalf("got %q %v for %s", got, err, x.raw)
		}
	}
}

func TestSubmittedButVerificationUnavailable(t *testing.T) {
	reads := 0
	posted := false
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			posted = true
			fmt.Fprint(w, `{"code":0,"data":{"id":7}}`)
			return
		}
		reads++
		if reads > 1 {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, `{"code":0,"data":{"id":7,"platform":"openai","type":"oauth","schedulable":true}}`)
	}))
	defer s.Close()
	client, _ := Client("")
	defer client.CloseIdleConnections()
	a := Admin{client, s.URL, "adm_sc_fixture"}
	if err := a.Disable(context.Background(), 7); !errors.Is(err, ErrUnverified) || !posted {
		t.Fatal(err, posted)
	}
}

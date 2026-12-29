package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestVerifyGitHubSignature(t *testing.T) {
	secret := []byte("top-secret")
	payload := []byte(`{"ref":"refs/heads/main"}`)

	mac := hmac.New(sha256.New, secret)
	mac.Write(payload)
	validSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	if !VerifyGitHubSignature(secret, payload, validSig) {
		t.Fatal("expected valid signature to pass")
	}
	if VerifyGitHubSignature([]byte("wrong"), payload, validSig) {
		t.Fatal("expected wrong secret to fail")
	}
	if VerifyGitHubSignature(secret, payload, "invalid-header") {
		t.Fatal("expected malformed header to fail")
	}
}

func TestParseGitHubEvent_PushAndForkPR(t *testing.T) {
	pushBody := []byte(`{
		"ref": "refs/heads/main",
		"after": "deadbeef1234",
		"deleted": false,
		"pusher": {"name": "zrz616"},
		"repository": {"full_name": "zrz616/dagforge"}
	}`)
	tr, err := ParseGitHubEvent("push", pushBody)
	if err != nil {
		t.Fatalf("ParseGitHubEvent push failed: %v", err)
	}
	if tr.Ignored || tr.GitBranch != "main" || tr.CommitSHA != "deadbeef1234" || tr.IsForkPR {
		t.Fatalf("unexpected push trigger: %+v", tr)
	}

	forkPRBody := []byte(`{
		"action": "opened",
		"sender": {"login": "external-contributor"},
		"repository": {"full_name": "zrz616/dagforge"},
		"pull_request": {
			"number": 42,
			"head": {"ref": "feat-x", "sha": "cafebabe9999", "repo": {"full_name": "external/dagforge"}},
			"base": {"repo": {"full_name": "zrz616/dagforge"}}
		}
	}`)
	prTr, err := ParseGitHubEvent("pull_request", forkPRBody)
	if err != nil {
		t.Fatalf("ParseGitHubEvent pull_request failed: %v", err)
	}
	if prTr.Ignored || !prTr.IsForkPR || prTr.GitRef != "refs/pull/42/head" || prTr.CommitSHA != "cafebabe9999" {
		t.Fatalf("unexpected fork PR trigger: %+v", prTr)
	}
}

package attest

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func expectVerify(t *testing.T, result string, want Expect) (Summary, error) {
	t.Helper()
	priv, pub := attestKey(t)
	env := attestSign(t, priv, attestInput(result))
	return Verify(context.Background(), pub, env, want)
}

const expectURI = "gosplan:task/r1/1.a@" + attestHead

func TestExpectZeroAcceptsFailed(t *testing.T) {
	s, err := expectVerify(t, "fail", Expect{})
	if err != nil {
		t.Fatalf("Expect{} on a FAILED statement: %v", err)
	}
	if s.Result != "FAILED" {
		t.Fatalf("result %q, want FAILED", s.Result)
	}
	if s.ResourceURI != expectURI {
		t.Fatalf("ResourceURI %q, want %q", s.ResourceURI, expectURI)
	}
}

func TestExpectFieldsMet(t *testing.T) {
	for name, want := range map[string]Expect{
		"result":      {Result: "PASSED"},
		"verifier":    {VerifierID: VerifierID},
		"resourceUri": {ResourceURI: expectURI},
		"levels":      {Levels: []string{Level("cmd:test"), Level("committed_work")}},
		"all":         {TreeSHA: attestTree, Result: "PASSED", VerifierID: VerifierID, ResourceURI: expectURI, Levels: []string{Level("cmd:test")}},
	} {
		t.Run(name, func(t *testing.T) {
			s, err := expectVerify(t, "pass", want)
			if err != nil {
				t.Fatalf("want accepted, got %v", err)
			}
			if s.Result != "PASSED" {
				t.Fatalf("result %q", s.Result)
			}
		})
	}
}

func TestExpectFieldsUnmet(t *testing.T) {
	cases := []struct {
		name   string
		result string
		want   Expect
		msg    string
	}{
		{"result", "fail", Expect{Result: "PASSED"}, "verificationResult is FAILED, want PASSED"},
		{"verifier", "pass", Expect{VerifierID: "https://example.invalid/x"}, "verifier.id is " + VerifierID + ", want https://example.invalid/x"},
		{"resourceUri", "pass", Expect{ResourceURI: "gosplan:task/r1/9.z@" + attestHead}, "resourceUri is " + expectURI + ", want gosplan:task/r1/9.z@" + attestHead},
		{"levels", "pass", Expect{Levels: []string{Level("cmd:test"), "GOSPLAN_GATE_cmd_nope"}}, "verifiedLevels lacks GOSPLAN_GATE_cmd_nope"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, err := expectVerify(t, c.result, c.want)
			var u *UnmetError
			if !errors.As(err, &u) {
				t.Fatalf("want *UnmetError, got %T %v", err, err)
			}
			if len(u.Failures) != 1 || u.Failures[0] != c.msg {
				t.Fatalf("failures %q, want [%q]", u.Failures, c.msg)
			}
			if err.Error() != c.msg {
				t.Fatalf("Error() %q", err.Error())
			}
			if s.TreeSHA != attestTree || s.Result == "" {
				t.Fatalf("summary not filled: %+v", s)
			}
		})
	}
}

func TestExpectSeveralUnmetAllReported(t *testing.T) {
	s, err := expectVerify(t, "fail", Expect{
		Result:      "PASSED",
		VerifierID:  "https://example.invalid/x",
		ResourceURI: "gosplan:other",
		Levels:      []string{"GOSPLAN_GATE_a", "GOSPLAN_GATE_b"},
	})
	var u *UnmetError
	if !errors.As(err, &u) {
		t.Fatalf("want *UnmetError, got %v", err)
	}
	if len(u.Failures) != 5 {
		t.Fatalf("want 5 failures, got %q", u.Failures)
	}
	for _, sub := range []string{"verificationResult", "verifier.id", "resourceUri", "lacks GOSPLAN_GATE_a", "lacks GOSPLAN_GATE_b"} {
		if !strings.Contains(err.Error(), sub) {
			t.Errorf("Error() lacks %q: %s", sub, err)
		}
	}
	if strings.Count(err.Error(), "; ") != 4 {
		t.Errorf("failures not joined with \"; \": %s", err)
	}
	if s.Result != "FAILED" {
		t.Fatalf("summary result %q", s.Result)
	}
}

func TestExpectStructureErrorsStayPlain(t *testing.T) {
	priv, _ := attestKey(t)
	_, other := attestKey(t)
	env := attestSign(t, priv, attestInput("pass"))
	_, err := Verify(context.Background(), other, env, Expect{Result: "PASSED"})
	var u *UnmetError
	if err == nil || errors.As(err, &u) {
		t.Fatalf("wrong key: want a plain error, got %T %v", err, err)
	}
	_, err = expectVerify(t, "pass", Expect{TreeSHA: strings.Repeat("0", 40)})
	if err == nil || errors.As(err, &u) {
		t.Fatalf("tree mismatch: want a plain error, got %T %v", err, err)
	}
}

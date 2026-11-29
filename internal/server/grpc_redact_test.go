package server

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRedactKeys(t *testing.T) {
	key := "ktms_" + strings.Repeat("0f", 32)
	err := redactKeys(status.Errorf(codes.NotFound, "no agent %q", key))
	if status.Code(err) != codes.NotFound || strings.Contains(err.Error(), key[5:21]) || !strings.Contains(err.Error(), "<key redacted>") {
		t.Fatalf("status: %v", err)
	}
	if err := redactKeys(errors.New("bad " + key)); strings.Contains(err.Error(), key[5:21]) {
		t.Fatalf("plain: %v", err)
	}
	st, _ := status.New(codes.ResourceExhausted, "limit for "+key).WithDetails(&errdetails.RetryInfo{})
	if got := status.Convert(redactKeys(st.Err())); got.Code() != codes.ResourceExhausted || len(got.Details()) != 1 || strings.Contains(got.Message(), key[5:21]) {
		t.Fatalf("details: %v %v", got, got.Details())
	}
	if err := redactKeys(fmt.Errorf("call %s: %w", key, status.Error(codes.NotFound, "x"))); strings.Contains(err.Error(), key[5:21]) {
		t.Fatalf("wrapped: %v", err)
	}
	same := status.Error(codes.NotFound, `no agent "bot"`)
	if redactKeys(same) != same || redactKeys(nil) != nil {
		t.Fatal("an error without a key changed")
	}
}

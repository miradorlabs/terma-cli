package sendas

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

func TestStatusReason(t *testing.T) {
	t.Parallel()
	info := protowire.AppendTag(nil, 1, protowire.BytesType)
	info = protowire.AppendString(info, "SIGN_IN_RETIRED")
	anyMsg := protowire.AppendTag(nil, 1, protowire.BytesType)
	anyMsg = protowire.AppendString(anyMsg, "type.googleapis.com/google.rpc.ErrorInfo")
	anyMsg = protowire.AppendTag(anyMsg, 2, protowire.BytesType)
	anyMsg = protowire.AppendBytes(anyMsg, info)
	status := protowire.AppendTag(nil, 1, protowire.VarintType)
	status = protowire.AppendVarint(status, 7)
	status = protowire.AppendTag(status, 3, protowire.BytesType)
	status = protowire.AppendBytes(status, anyMsg)
	if got := Reason(status); got != "SIGN_IN_RETIRED" {
		t.Fatalf("protobuf: %q", got)
	}
	jsonStatus := []byte(`{"code":7,"message":"m","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ORG_NOT_ACCESSIBLE","domain":"gateway"}]}`)
	if got := Reason(jsonStatus); got != "ORG_NOT_ACCESSIBLE" {
		t.Fatalf("JSON: %q", got)
	}
	if got := Reason([]byte(`{"code":"x","message":"an API key's refusal"}`)); got != "" {
		t.Fatalf("no reason: %q", got)
	}
}

func TestIsWebPage(t *testing.T) {
	t.Parallel()
	partial := protowire.AppendTag(nil, 2, protowire.BytesType)
	partial = protowire.AppendString(partial, strings.Repeat("x", 58))
	partialSuccess := protowire.AppendTag(nil, 1, protowire.BytesType)
	partialSuccess = protowire.AppendBytes(partialSuccess, partial)
	if !strings.HasPrefix(string(partialSuccess), "\n<") {
		t.Fatalf("partial success starts %q, want the bytes that read as a newline and a tag", partialSuccess[:2])
	}
	for _, tc := range []struct {
		name, contentType, body string
		want                    bool
	}{
		{"empty", "", "", false},
		{"empty protobuf", "application/x-protobuf", "", false},
		{"empty JSON", "application/json", "{}", false},
		{"JSON as text", "text/plain; charset=utf-8", `{"partialSuccess":{"errorMessage":"<html>"}}`, false},
		{"protobuf that starts like markup", "application/x-protobuf", string(partialSuccess), false},
		{"HTML type", "text/html; charset=UTF-8", "Sign in", true},
		{"HTML type with a broken parameter", "text/html; charset", "Sign in", true},
		{"XHTML type", "application/xhtml+xml", "Sign in", true},
		{"page without a type", "", "<!DOCTYPE html><html></html>", true},
		{"indented page without a type", "", "\r\n  <html></html>", true},
		{"page after a byte-order mark", "", "\ufeff<!DOCTYPE html>", true},
		{"page under the type asked for", "application/x-protobuf", "<html></html>", true},
	} {
		if got := IsWebPage(tc.contentType, []byte(tc.body)); got != tc.want {
			t.Errorf("%s: IsWebPage = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestWireFields(t *testing.T) {
	t.Parallel()
	msg := protowire.AppendTag(nil, 1, protowire.VarintType)
	msg = protowire.AppendVarint(msg, 300)
	msg = protowire.AppendTag(msg, 2, protowire.Fixed32Type)
	msg = protowire.AppendFixed32(msg, 9)
	msg = protowire.AppendTag(msg, 3, protowire.BytesType)
	msg = protowire.AppendString(msg, "first")
	msg = protowire.AppendTag(msg, 3, protowire.BytesType)
	msg = protowire.AppendString(msg, "second")
	var got []WireField
	for f := range WireFields(msg) {
		got = append(got, f)
	}
	if len(got) != 4 || got[0].Varint != 300 || got[1].Type != protowire.Fixed32Type || string(got[2].Bytes) != "first" || string(got[3].Bytes) != "second" {
		t.Fatalf("fields = %+v", got)
	}
	if b := WireBytes(msg, 3); string(b) != "first" {
		t.Fatalf("WireBytes(3) = %q, want the first", b)
	}
	if b := WireBytes(msg, 4); b != nil {
		t.Fatalf("WireBytes(4) = %q, want none", b)
	}
	cut := msg[:len(msg)-1]
	n := 0
	for range WireFields(cut) {
		n++
	}
	if n != 3 {
		t.Fatalf("read %d fields of a message cut short in its fourth, want 3", n)
	}
	short := protowire.AppendTag(nil, 3, protowire.BytesType)
	short = protowire.AppendString(short, "second")
	if b := WireBytes(short[:len(short)-1], 3); b != nil {
		t.Fatalf("WireBytes read %q from a field cut short", b)
	}
	seq := WireFields(msg)
	for f := range seq {
		if f.Num != 1 {
			t.Fatalf("walked on to field %d after a break", f.Num)
		}
		break
	}
	for range 2 {
		var again []WireField
		for f := range seq {
			again = append(again, f)
		}
		if len(again) != 4 || again[0].Varint != 300 || string(again[3].Bytes) != "second" {
			t.Fatalf("a sequence walked again read %+v, want the four fields from the start", again)
		}
	}
}

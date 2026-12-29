package sendas

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"mime"
	"regexp"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
)

const ProjectHeader = "X-Mirador-Project"

const AccountUnreadable = "unreadable"

const (
	LostSignedOut       = "signed_out"
	LostUnreadable      = "unreadable"
	LostAccountConflict = "account_conflict"
	LostAmbiguousPush   = "ambiguous_push"
	LostTurnEnded       = "turn_ended"
	LostRefused         = "refused"
)

const NoPersonLane = "no_person"

const ReasonSignInRetired = "SIGN_IN_RETIRED"

type SignIn interface {
	Account() string
	Token(ctx context.Context, account string) (string, error)
	Refused(ctx context.Context, token string)
	Retired(token string)
}

var ErrWebPage = errors.New("the network answered with a web page instead of Terma (a captive portal or proxy sign-in page?)")

var markup = regexp.MustCompile(`^\x{FEFF}?\s*<[!?A-Za-z]`)

func IsWebPage(contentType string, body []byte) bool {
	mt, _, _ := mime.ParseMediaType(contentType)
	return mt == "text/html" || mt == "application/xhtml+xml" || markup.Match(body)
}

const errorInfoType = "google.rpc.ErrorInfo"

func Reason(body []byte) string {
	if reason := jsonReason(body); reason != "" {
		return reason
	}
	for f := range WireFields(body) {
		if f.Num == 3 && f.Type == protowire.BytesType {
			if reason := errorInfoReason(f.Bytes); reason != "" {
				return reason
			}
		}
	}
	return ""
}

func errorInfoReason(anyMsg []byte) string {
	if !strings.HasSuffix(string(WireBytes(anyMsg, 1)), errorInfoType) {
		return ""
	}
	return string(WireBytes(WireBytes(anyMsg, 2), 1))
}

type WireField struct {
	Num    protowire.Number
	Type   protowire.Type
	Bytes  []byte
	Varint uint64
}

func WireFields(msg []byte) iter.Seq[WireField] {
	return func(yield func(WireField) bool) {
		for b := msg; len(b) > 0; {
			num, typ, n := protowire.ConsumeTag(b)
			if n < 0 {
				return
			}
			b = b[n:]
			f := WireField{Num: num, Type: typ}
			switch typ {
			case protowire.BytesType:
				f.Bytes, n = protowire.ConsumeBytes(b)
			case protowire.VarintType:
				f.Varint, n = protowire.ConsumeVarint(b)
			default:
				n = protowire.ConsumeFieldValue(num, typ, b)
			}
			if n < 0 || !yield(f) {
				return
			}
			b = b[n:]
		}
	}
}

func WireBytes(b []byte, num protowire.Number) []byte {
	for f := range WireFields(b) {
		if f.Num == num && f.Type == protowire.BytesType {
			return f.Bytes
		}
	}
	return nil
}

func jsonReason(body []byte) string {
	var status struct {
		Details []struct {
			Type   string `json:"@type"`
			Reason string `json:"reason"`
		} `json:"details"`
	}
	if json.Unmarshal(body, &status) != nil {
		return ""
	}
	for _, d := range status.Details {
		if strings.HasSuffix(d.Type, errorInfoType) && d.Reason != "" {
			return d.Reason
		}
	}
	return ""
}

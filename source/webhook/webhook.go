// Package webhook verifies HMAC signatures and normalizes generic inbound webhooks.
package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/Aether-Runtime/wireway/event"
)

func Verify(key, sig string, body []byte) bool {
	if key == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(body)
	b, err := hex.DecodeString(sig)
	return err == nil && hmac.Equal(b, mac.Sum(nil))
}

func Normalize(name string, h http.Header, b []byte) event.Event {
	var value any
	if event.DecodeJSON(b, &value) != nil || value == nil {
		value = string(b)
	}
	headers := map[string]string{}
	for k, v := range h {
		headers[strings.ToLower(k)] = strings.Join(v, ", ")
	}
	return event.New("webhook."+name, "webhook:"+name, event.Data{"headers": headers, "body": value})
}

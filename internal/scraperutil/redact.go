package scraperutil

import (
	"net/url"
	"strings"
)

var secretKeyExact = map[string]bool{
	"api_key": true, "apikey": true, "auth": true, "code": true,
	"key": true, "oauth_token": true, "passwd": true, "password": true,
	"pwd": true, "secret": true, "session": true, "sid": true,
	"sig": true, "token": true,
	"jwt": true, "bearer": true, "hmac": true,
}

var secretKeyFragments = []string{
	"sign", "secret", "token", "pass", "pwd", "cred", "auth", "session", "oauth", "key",
}

func isSecretQueryKey(key string) bool {
	k := strings.ToLower(key)
	if k == "keyword" {
		return false
	}
	if secretKeyExact[k] {
		return true
	}
	for _, frag := range secretKeyFragments {
		if strings.Contains(k, frag) {
			return true
		}
	}
	return false
}

// RedactSourceURL strips userinfo, fragment, and secret query parameters from
// input while retaining non-secret identifiers (v=, id=, sn=, keyword=).
func RedactSourceURL(input string) string {
	u, err := url.Parse(input)
	if err != nil {
		return input
	}
	u.User = nil
	u.Fragment = ""
	q := u.Query()
	for k := range q {
		if isSecretQueryKey(k) {
			q.Del(k)
		}
	}
	if len(q) > 0 {
		u.RawQuery = q.Encode()
	} else {
		u.RawQuery = ""
	}
	return u.String()
}

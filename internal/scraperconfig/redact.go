package scraperconfig

import "net/url"

// RedactedValue is the placeholder used for sensitive fields in redacted output.
const RedactedValue = "•••••"

// Redact returns a copy of the ProxyConfig with sensitive profile credentials redacted.
func (pc ProxyConfig) Redact() ProxyConfig {
	pc.Profiles = redactProxyProfiles(pc.Profiles)
	return pc
}

// Redact returns a copy of the ProxyProfile with username, password, and URL-embedded credentials redacted.
func (p ProxyProfile) Redact() ProxyProfile {
	p.Username = redactString(p.Username)
	p.Password = redactString(p.Password)
	p.URL = redactURLCredentials(p.URL)
	return p
}

func redactString(s string) string {
	if s == "" {
		return ""
	}
	return RedactedValue
}

func redactURLCredentials(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return redactString(rawURL)
	}
	if u.User != nil {
		u.User = url.UserPassword(RedactedValue, RedactedValue)
	}
	return u.String()
}

func redactProxyProfiles(profiles map[string]ProxyProfile) map[string]ProxyProfile {
	if profiles == nil {
		return nil
	}
	result := make(map[string]ProxyProfile, len(profiles))
	for k, v := range profiles {
		result[k] = v.Redact()
	}
	return result
}

package config

import (
	"encoding/json/jsontext"
	"strconv"
	"strings"
	"testing"
)

var decodeContainers = []struct {
	wrap    func(string) string
	name    string
	parent  string
	members []jsonMember
}{
	{wrap: smtpDocument, name: "account", parent: "/smtp/primary", members: accountMembers},
	{wrap: groupDocument, name: "route group", parent: "/routing/0", members: routeGroupMembers},
	{wrap: ruleDocument, name: "subject rule", parent: "/routing/0/rules/0", members: subjectRuleMembers},
	{wrap: targetDocument, name: "default target", parent: "/routing/0/default", members: targetMembers},
}

func TestDecodeConfig_RejectsEmptyDocuments(t *testing.T) {
	for _, document := range []string{"", " \t\n "} {
		_, err := decodeConfig([]byte(document))
		want := "configuration file is empty"
		if err == nil || err.Error() != want {
			t.Errorf("document %q: expected %q, got %v", document, want, err)
		}
	}
}

func TestDecodeConfig_RootMustBeObject(t *testing.T) {
	for _, document := range []string{`null`, `[]`, `["x"]`, `"text"`, `42`, `nul`, `  [1]`, ` null`} {
		_, err := decodeConfig([]byte(document))
		want := "(root): expected a JSON object"
		if err == nil || err.Error() != want {
			t.Errorf("document %q: expected %q, got %v", document, want, err)
		}
	}
}

func TestDecodeConfig_SyntaxErrors(t *testing.T) {
	tests := []struct {
		name     string
		document string
		location string
		offset   int
	}{
		{name: "line comment", document: `{} // done`, offset: 3},
		{name: "single quotes", document: "{'smtp':null}", offset: 1},
		{name: "trailing garbage", document: `{} x`, offset: 3},
		{name: "trailing bracket", document: `{} ]`, offset: 3},
		{name: "second document", document: `{} {}`, offset: 3},
		{name: "byte order mark", document: "\xef\xbb\xbf{}", offset: 0},
		{name: "invalid utf-8 inside member", document: "{\"channels\":\"\xff\"}", location: "/channels", offset: 13},
		{name: "garbage", document: `@`, offset: 0},
		{name: "missing comma between groups", document: `{"routing":[{"emails":["a@example.com"]} {"emails":["b@example.com"]}]}`, location: "/routing", offset: 41},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decodeConfig([]byte(tt.document))
			want := "invalid JSON syntax at byte offset " + strconv.Itoa(tt.offset)
			if tt.location != "" {
				want = tt.location + ": " + want
			}
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestDecodeConfig_TruncatedDocument(t *testing.T) {
	tests := []struct {
		name     string
		document string
		want     string
	}{
		{name: "at root", document: `{`, want: "truncated JSON at byte offset 1"},
		{name: "inside member name", document: `{"smtp"`, want: "/smtp: truncated JSON at byte offset 7"},
		{name: "inside member", document: `{"smtp": {`, want: "/smtp: truncated JSON at byte offset 10"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decodeConfig([]byte(tt.document))
			if err == nil || err.Error() != tt.want {
				t.Fatalf("expected %q, got %v", tt.want, err)
			}
		})
	}
}

func TestDecodeConfig_TrailingWhitespaceAllowed(t *testing.T) {
	raw, err := decodeConfig([]byte(smtpOnlyJSON + "\n\n\t "))
	if err != nil {
		t.Fatalf("decodeConfig unexpected error: %v", err)
	}
	if raw.SMTP == nil || raw.SMTP.Primary == nil {
		t.Fatalf("expected the primary account to be decoded, got %+v", raw.SMTP)
	}
}

func TestDecodeConfig_DuplicateMembers(t *testing.T) {
	_, err := decodeConfig([]byte(`{"smtp":{"primary":{"host":"a.example.com","host":"b.example.com"}}}`))
	want := "/smtp/primary/host: duplicate object member name"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}

	_, err = decodeConfig([]byte(`{"channels":{"LEAK-BadKey":{},"LEAK-BadKey":{}}}`))
	want = "/channels: duplicate object member name"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
	if strings.Contains(err.Error(), secretMarker) {
		t.Fatalf("duplicate invalid channel key leaked secret marker: %v", err)
	}

	_, err = decodeConfig([]byte("{\"channels\":{\"LEAK-BadKey\":{\"type\":\"\xff\"}}}"))
	if err == nil || !strings.HasPrefix(err.Error(), "/channels: invalid JSON syntax") {
		t.Fatalf("expected sanitized /channels syntax error, got %v", err)
	}
	if strings.Contains(err.Error(), secretMarker) {
		t.Fatalf("invalid channel key leaked secret marker in syntax error: %v", err)
	}
}

func TestDecodeConfig_UnknownMembers(t *testing.T) {
	tests := []struct {
		name     string
		document string
		path     string
	}{
		{name: "root member", document: `{"extra":1}`, path: "/extra"},
		{name: "root is case sensitive", document: `{"SMTP":{}}`, path: "/SMTP"},
		{name: "smtp member", document: `{"smtp":{"tls":true}}`, path: "/smtp/tls"},
		{name: "account member", document: `{"smtp":{"primary":{"username":"x"}}}`, path: "/smtp/primary/username"},
		{name: "route group member", document: `{"routing":[{"emails":["a@example.com"],"Emails":[]}]}`, path: "/routing/0/Emails"},
		{name: "subject rule member", document: `{"routing":[{"emails":["a@example.com"],"rules":[{"subject_match":"a","channels":["x"],"pattern":"x"}]}]}`, path: "/routing/0/rules/0/pattern"},
		{name: "default target holds unknown member", document: `{"routing":[{"emails":["a@example.com"],"default":{"targets":[]}}]}`, path: "/routing/0/default/targets"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decodeConfig([]byte(tt.document))
			want := tt.path + ": unknown object member"
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestDecodeConfig_ObjectsRequired(t *testing.T) {
	tests := []struct {
		name     string
		document string
		path     string
	}{
		{name: "smtp holds array", document: `{"smtp":[]}`, path: "/smtp"},
		{name: "primary holds string", document: `{"smtp":{"primary":"x"}}`, path: "/smtp/primary"},
		{name: "backup holds number", document: `{"smtp":{"primary":` + validAccountJSON + `,"backup":5}}`, path: "/smtp/backup"},
		{name: "routing holds string", document: `{"routing":["x"]}`, path: "/routing/0"},
		{name: "rules hold string", document: `{"routing":[{"emails":["a@example.com"],"rules":["x"]}]}`, path: "/routing/0/rules/0"},
		{name: "default holds array", document: `{"routing":[{"emails":["a@example.com"],"default":[]}]}`, path: "/routing/0/default"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decodeConfig([]byte(tt.document))
			want := tt.path + ": expected a JSON object"
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestDecodeConfig_NullAllowedOnlyForOptionalContainers(t *testing.T) {
	tests := []struct {
		check    func(*rawConfig) bool
		name     string
		document string
	}{
		{
			name:     "backup account",
			document: `{"smtp":{"primary":` + validAccountJSON + `,"backup":null}}`,
			check:    func(raw *rawConfig) bool { return raw.SMTP.Primary != nil && raw.SMTP.Backup == nil },
		},
		{
			name:     "channels section",
			document: `{"smtp":{"primary":` + validAccountJSON + `},"channels":null}`,
			check:    func(raw *rawConfig) bool { return raw.Channels == nil },
		},
		{
			name:     "routing section",
			document: `{"smtp":{"primary":` + validAccountJSON + `},"routing":null}`,
			check:    func(raw *rawConfig) bool { return raw.Routing == nil },
		},
		{
			name:     "default target stays absent",
			document: `{"smtp":{"primary":` + validAccountJSON + `},"routing":[{"emails":["a@example.com"],"rules":[],"default":null}]}`,
			check:    func(raw *rawConfig) bool { return len(raw.Routing) == 1 && raw.Routing[0].Default == nil },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := decodeConfig([]byte(tt.document))
			if err != nil {
				t.Fatalf("decodeConfig unexpected error: %v", err)
			}
			if !tt.check(raw) {
				t.Errorf("expected the optional container to stay absent, got %+v", raw)
			}
		})
	}
}

func TestDecodeConfig_MissingRequiredMembers(t *testing.T) {
	for _, container := range decodeContainers {
		for index, member := range container.members {
			if !member.required {
				continue
			}
			t.Run(container.name+" without "+member.name, func(t *testing.T) {
				document := container.wrap(jsonObject(withoutMember(container.members, index)))
				_, err := decodeConfig([]byte(document))
				want := container.parent + "/" + member.name + ": missing required member"
				if err == nil || err.Error() != want {
					t.Fatalf("expected %q, got %v", want, err)
				}
			})
		}
	}
}

func TestDecodeConfig_OptionalMembersMayBeAbsent(t *testing.T) {
	for _, container := range decodeContainers {
		t.Run(container.name, func(t *testing.T) {
			document := container.wrap(jsonObject(requiredMembers(container.members)))
			if _, err := decodeConfig([]byte(document)); err != nil {
				t.Fatalf("decodeConfig unexpected error: %v", err)
			}
		})
	}

	raw, err := decodeConfig([]byte(smtpOnlyJSON))
	if err != nil {
		t.Fatalf("decodeConfig unexpected error: %v", err)
	}
	if raw.SMTP.Backup != nil || raw.Channels != nil || raw.Routing != nil {
		t.Errorf("expected optional containers to stay absent, got %+v", raw)
	}

	raw, err = decodeConfig([]byte(`{"smtp":{}}`))
	if err != nil {
		t.Fatalf("decodeConfig unexpected error for an empty smtp section: %v", err)
	}
	if raw.SMTP == nil || raw.SMTP.Primary != nil || raw.SMTP.Backup != nil {
		t.Errorf("expected an smtp section without accounts, got %+v", raw.SMTP)
	}
}

func TestDecodeConfig_NullMembersRejected(t *testing.T) {
	for _, container := range decodeContainers {
		for index, member := range container.members {
			if member.nullable {
				continue
			}
			t.Run(container.name+" null "+member.name, func(t *testing.T) {
				document := container.wrap(jsonObject(withNullMember(container.members, index)))
				_, err := decodeConfig([]byte(document))
				want := container.parent + "/" + member.name + ": null is not allowed"
				if err == nil || err.Error() != want {
					t.Fatalf("expected %q, got %v", want, err)
				}
			})
		}
	}
}

func TestDecodeConfig_NullRejectedOutsideMembers(t *testing.T) {
	tests := []struct {
		name     string
		document string
		parent   string
		member   string
	}{
		{name: "smtp section", document: `{"smtp":null}`, member: "smtp"},
		{name: "primary account", document: `{"smtp":{"primary":null}}`, parent: "/smtp", member: "primary"},
		{name: "routing group", document: `{"routing":[null]}`, parent: "/routing", member: "0"},
		{name: "email element", document: `{"routing":[{"emails":["a@example.com",null]}]}`, parent: "/routing/0/emails", member: "1"},
		{name: "rule element", document: `{"routing":[{"emails":["a@example.com"],"rules":[null]}]}`, parent: "/routing/0/rules", member: "0"},
		{name: "channel reference element", document: `{"routing":[{"emails":["a@example.com"],"rules":[{"subject_match":"a","channels":["x",null]}]}]}`, parent: "/routing/0/rules/0/channels", member: "1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decodeConfig([]byte(tt.document))
			want := string(jsontext.Pointer(tt.parent).AppendToken(tt.member)) + ": null is not allowed"
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestDecodeConfig_TypeMismatches(t *testing.T) {
	tests := []struct {
		name     string
		document string
		want     string
	}{
		{name: "port string", document: `{"smtp":{"primary":{"host":"mail.example.com","port":"587"}}}`, want: "/smtp/primary/port: expected number, got string"},
		{name: "port boolean", document: `{"smtp":{"primary":{"host":"mail.example.com","port":true}}}`, want: "/smtp/primary/port: expected number, got boolean"},
		{name: "host number", document: `{"smtp":{"primary":{"host":5}}}`, want: "/smtp/primary/host: expected string, got number"},
		{name: "channels array", document: `{"channels":[]}`, want: "/channels: expected object, got array"},
		{name: "routing object", document: `{"routing":{}}`, want: "/routing: expected array, got object"},
		{name: "emails string", document: `{"routing":[{"emails":"a@example.com"}]}`, want: "/routing/0/emails: expected array, got string"},
		{name: "email number", document: `{"routing":[{"emails":[5]}]}`, want: "/routing/0/emails/0: expected string, got number"},
		{name: "attachments string", document: `{"routing":[{"emails":["a@example.com"],"rules":[{"subject_match":"a","channels":["x"],"attachments":"true"}]}]}`, want: "/routing/0/rules/0/attachments: expected boolean, got string"},
		{name: "reference number", document: `{"routing":[{"emails":["a@example.com"],"rules":[{"subject_match":"a","channels":[5]}]}]}`, want: "/routing/0/rules/0/channels/0: expected string, got number"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decodeConfig([]byte(tt.document))
			if err == nil || err.Error() != tt.want {
				t.Fatalf("expected %q, got %v", tt.want, err)
			}
		})
	}
}

func TestDecodeConfig_PortMustBeInteger(t *testing.T) {
	for _, port := range []string{"587.5", "5.0", "1e3", "99999999999999999999"} {
		t.Run(port, func(t *testing.T) {
			_, err := decodeConfig([]byte(`{"smtp":{"primary":{"host":"mail.example.com","port":` + port + `}}}`))
			want := "/smtp/primary/port: expected an integer"
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestDecodeConfig_FailsFastOnFirstStructuralError(t *testing.T) {
	_, err := decodeConfig([]byte(`{"routing":[{"emails":[null]}],"smtp":null}`))
	want := "/smtp: null is not allowed"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestDecodeConfig_ErrorsNeverContainSecrets(t *testing.T) {
	documents := []string{
		`{"smtp":{"primary":{"host":"mail.example.com","password":"LEAK-pw" "port":587}}}`,
		`{"smtp":{"primary":{"port":"LEAK-port"}}}`,
		`{"smtp":{"primary":{"host":"mail.example.com","host":"LEAK-other"}}}`,
		`{"smtp":{"primary":{"mail":null,"password":"LEAK-pw"}}}`,
		`{"smtp":null,"routing":[{"emails":["LEAK-mail@example.com",null]}]}`,
		`{"smtp":{"primary":{"host":"mail.example.com","pasword":"LEAK-pw"}}}`,
		`{"smtp":{"primary":{"password":"LEAK-pw"`,
	}

	for _, document := range documents {
		_, err := decodeConfig([]byte(document))
		if err == nil {
			t.Errorf("document %s: expected an error", document)
			continue
		}
		if strings.Contains(err.Error(), secretMarker) {
			t.Errorf("decode error leaks a secret value: %v", err)
		}
	}
}

package config

import (
	"errors"
	"slices"
	"strconv"
	"testing"
)

func ruleGroup(rules, target string) string {
	return `{"emails":["a@example.com"],"rules":[` + rules + `],"default":` + target + `}`
}

func TestBuildRouting_ValidGroups(t *testing.T) {
	cfg, err := loadConfig(t, routedDocument(`[
  {"emails": [" Sales@Example.com "], "rules": [{"subject_match": "(?i)order", "channels": ["tg"]}]},
  {"emails": ["marketing@example.com"], "default": {"channels": ["tg"], "attachments": true}},
  {"emails": ["ops@example.org"], "rules": [], "default": {"channels": ["tg"]}}
]`))
	if err != nil {
		t.Fatalf("LoadConfig unexpected error: %v", err)
	}
	if len(cfg.Routing) != 3 {
		t.Fatalf("expected 3 routing groups, got %d", len(cfg.Routing))
	}
	if len(cfg.Routing[0].Emails) != 1 || cfg.Routing[0].Emails[0] != "sales@example.com" {
		t.Errorf("expected the normalized email, got %v", cfg.Routing[0].Emails)
	}
	if len(cfg.Routing[0].Rules) != 1 || cfg.Routing[0].Default != nil {
		t.Errorf("unexpected first group: %+v", cfg.Routing[0])
	}
	if cfg.Routing[1].Default == nil || !cfg.Routing[1].Default.Attachments {
		t.Errorf("unexpected second group: %+v", cfg.Routing[1])
	}
	if len(cfg.Routing[2].Rules) != 0 || cfg.Routing[2].Default == nil {
		t.Errorf("unexpected third group: %+v", cfg.Routing[2])
	}
}

func TestBuildRouting_EmptyAndAbsentRouting(t *testing.T) {
	for _, document := range []string{smtpOnlyJSON, routingDocument(`[]`)} {
		cfg, err := loadConfig(t, document)
		if err != nil {
			t.Fatalf("LoadConfig unexpected error: %v", err)
		}
		if len(cfg.Routing) != 0 {
			t.Errorf("expected no routing groups, got %d", len(cfg.Routing))
		}
	}
}

func TestBuildRouting_InvalidEmails(t *testing.T) {
	for _, tt := range invalidEmails {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(t, routedDocument(`[{"emails":[`+quoted(tt.email)+`],"default":{"channels":["tg"]}}]`))
			want := "/routing/0/emails/0: must be a bare email address"
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestBuildRouting_EmailsMustNotBeEmpty(t *testing.T) {
	_, err := loadConfig(t, routedDocument(`[{"emails":[],"default":{"channels":["tg"]}}]`))
	want := "/routing/0/emails: must not be empty"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestBuildRouting_DuplicateEmails(t *testing.T) {
	tests := []struct {
		name    string
		routing string
		want    string
	}{
		{
			name:    "within a group",
			routing: `[{"emails":["a@example.com"," A@Example.com "],"default":{"channels":["tg"]}}]`,
			want:    "/routing/0/emails/1: duplicate email address already defined at /routing/0/emails/0",
		},
		{
			name:    "across groups",
			routing: `[{"emails":["a@example.com"],"default":{"channels":["tg"]}},{"emails":["A@example.com"],"default":{"channels":["tg"]}}]`,
			want:    "/routing/1/emails/0: duplicate email address already defined at /routing/0/emails/0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(t, routedDocument(tt.routing))
			if err == nil || err.Error() != tt.want {
				t.Fatalf("expected %q, got %v", tt.want, err)
			}
		})
	}
}

func TestBuildRouting_GroupNeedsRulesOrDefault(t *testing.T) {
	tests := []struct {
		name    string
		routing string
		index   int
	}{
		{name: "neither rules nor default", routing: `[{"emails":["a@example.com"]}]`},
		{name: "empty rules", routing: `[{"emails":["a@example.com"],"rules":[]}]`},
		{name: "second group", routing: `[{"emails":["a@example.com"],"default":{"channels":["tg"]}},{"emails":["b@example.com"]}]`, index: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadConfig(t, routedDocument(tt.routing))
			want := "/routing/" + strconv.Itoa(tt.index) + ": must define at least one rule or a default target"
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestBuildRouting_SubjectMatchMustNotBeEmpty(t *testing.T) {
	group := ruleGroup(`{"subject_match":"","channels":["tg"]}`, `{"channels":["tg"]}`)
	_, err := loadConfig(t, routedDocument(`[`+group+`]`))
	want := "/routing/0/rules/0/subject_match: must not be empty"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestBuildRouting_SubjectMatchMustCompile(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		code    string
	}{
		{name: "unclosed group", pattern: "(", code: "missing closing )"},
		{name: "unclosed class", pattern: "[a-", code: "missing closing ]"},
		{name: "leading repetition", pattern: "*x", code: "missing argument to repetition operator"},
		{name: "invalid repeat range", pattern: "a{2,1}", code: "invalid repeat count"},
		{name: "invalid escape", pattern: `a\q`, code: "invalid escape sequence"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule := `{"subject_match":` + quoted(tt.pattern) + `,"channels":["tg"]}`
			_, err := loadConfig(t, routedDocument(`[`+ruleGroup(rule, `{"channels":["tg"]}`)+`]`))
			want := "/routing/0/rules/0/subject_match: invalid regular expression (" + tt.code + ")"
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q, got %v", want, err)
			}
		})
	}
}

func TestBuildRouting_SubjectRegexesKeepWhitespace(t *testing.T) {
	group := ruleGroup(`{"subject_match":"(?i)order ","channels":["tg"]}`, `{"channels":["tg"]}`)
	cfg, err := loadConfig(t, routedDocument(`[`+group+`]`))
	if err != nil {
		t.Fatalf("LoadConfig unexpected error: %v", err)
	}
	assertEqual(t, "pattern", cfg.Routing[0].Rules[0].MatchRegex.String(), "(?i)order ")
}

func TestBuildRouting_ChannelReferences(t *testing.T) {
	tests := []struct {
		name   string
		refs   string
		want   string
		inRule bool
	}{
		{name: "duplicate in rule", refs: `["tg","tg"]`, inRule: true, want: "/routing/0/rules/0/channels/1: duplicate channel reference"},
		{name: "unknown in rule", refs: `["LEAK-unknown"]`, inRule: true, want: "/routing/0/rules/0/channels/0: unknown channel reference"},
		{name: "case sensitive reference", refs: `["TG"]`, inRule: true, want: "/routing/0/rules/0/channels/0: unknown channel reference"},
		{name: "empty in rule", refs: `[]`, inRule: true, want: "/routing/0/rules/0/channels: must not be empty"},
		{name: "duplicate in default", refs: `["tg","tg"]`, want: "/routing/0/default/channels/1: duplicate channel reference"},
		{name: "unknown in default", refs: `["LEAK-unknown"]`, want: "/routing/0/default/channels/0: unknown channel reference"},
		{name: "empty in default", refs: `[]`, want: "/routing/0/default/channels: must not be empty"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rule := `{"subject_match":"a","channels":["tg"]}`
			target := `{"channels":["tg"]}`
			if tt.inRule {
				rule = `{"subject_match":"a","channels":` + tt.refs + `}`
			} else {
				target = `{"channels":` + tt.refs + `}`
			}
			_, err := loadConfig(t, routedDocument(`[`+ruleGroup(rule, target)+`]`))
			if err == nil || err.Error() != tt.want {
				t.Fatalf("expected %q, got %v", tt.want, err)
			}
		})
	}
}

func TestBuildRouting_ReferencesRequireChannelsSection(t *testing.T) {
	_, err := loadConfig(t, routingDocument(`[{"emails":["a@example.com"],"default":{"channels":["tg"]}}]`))
	want := "/routing/0/default/channels/0: unknown channel reference"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestBuildRouting_RuleWithoutDefaultKeepsAttachmentsDefault(t *testing.T) {
	group := ruleGroup(`{"subject_match":"a","channels":["tg"]}`, `null`)
	cfg, err := loadConfig(t, routedDocument(`[`+group+`]`))
	if err != nil {
		t.Fatalf("LoadConfig unexpected error: %v", err)
	}
	rule := cfg.Routing[0].Rules[0]
	assertEqual(t, "attachments", rule.Attachments, false)
	if !slices.Equal(rule.Channels, []string{"tg"}) {
		t.Errorf("unexpected rule channels: %v", rule.Channels)
	}
	if cfg.Routing[0].Default != nil {
		t.Errorf("expected no default target, got %+v", cfg.Routing[0].Default)
	}
}

func TestBuildRouting_IndexesMatchDocumentOrder(t *testing.T) {
	_, err := loadConfig(t, routedDocument(`[
  {"emails":["a@example.com"],"default":{"channels":["tg"]}},
  {"emails":["b@example.com"],"rules":[{"subject_match":"x","channels":["tg"]},{"subject_match":"(","channels":["tg"]}]}
]`))
	want := "/routing/1/rules/1/subject_match: invalid regular expression (missing closing ))"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

func TestRegexErrorCode_Fallback(t *testing.T) {
	assertEqual(t, "regexErrorCode", regexErrorCode(errors.New("generic")), "invalid expression")
}

func TestBuildRouting_AggregatesGroupErrorsInOrder(t *testing.T) {
	_, err := loadConfig(t, routedDocument(`[
  {"emails":["a@example.com"],"default":{"channels":["tg"]}},
  {"emails":["b@example.com","B@example.com"],"rules":[{"subject_match":"(","channels":["tg","tg"]}]}
]`))
	want := "/routing/1/emails/1: duplicate email address already defined at /routing/1/emails/0\n" +
		"/routing/1/rules/0/subject_match: invalid regular expression (missing closing ))\n" +
		"/routing/1/rules/0/channels/1: duplicate channel reference"
	if err == nil || err.Error() != want {
		t.Fatalf("expected %q, got %v", want, err)
	}
}

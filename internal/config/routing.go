package config

import (
	"encoding/json/jsontext"
	"errors"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
)

// DeliveryTarget lists the channels and attachment policy used when no subject rule matches.
type DeliveryTarget struct {
	Channels    []string
	Attachments bool
}

// SubjectRule routes messages whose subject matches MatchRegex to a fixed set of channels.
type SubjectRule struct {
	MatchRegex  *regexp.Regexp
	Channels    []string
	Attachments bool
}

// RouteGroup binds recipient emails to ordered subject rules and an optional default target.
type RouteGroup struct {
	Default *DeliveryTarget
	Emails  []string
	Rules   []SubjectRule
}

func buildRouting(raw []rawRouteGroup, channels map[string]jsontext.Value) ([]RouteGroup, error) {
	groups := make([]RouteGroup, 0, len(raw))
	errs := make([]error, 0, len(raw))
	seen := make(map[string]jsontext.Pointer)
	for i, group := range raw {
		path := routingPath.AppendToken(strconv.Itoa(i))
		built, groupErrs := buildRouteGroup(group, path, channels, seen)
		groups = append(groups, built)
		errs = append(errs, groupErrs...)
	}
	return groups, errors.Join(errs...)
}

func buildRouteGroup(raw rawRouteGroup, path jsontext.Pointer, channels map[string]jsontext.Value, seen map[string]jsontext.Pointer) (RouteGroup, []error) {
	group := RouteGroup{
		Emails: make([]string, 0, len(raw.Emails)),
		Rules:  make([]SubjectRule, 0, len(raw.Rules)),
	}
	errs := make([]error, 0, len(raw.Emails)+len(raw.Rules)+2)
	emailsPath := path.AppendToken("emails")
	if len(raw.Emails) == 0 {
		errs = append(errs, invalidAt(emailsPath, "must not be empty"))
	}
	for i, email := range raw.Emails {
		emailPath := emailsPath.AppendToken(strconv.Itoa(i))
		normalized, ok := parseBareEmail(email)
		if !ok {
			errs = append(errs, invalidAt(emailPath, "must be a bare email address"))
			continue
		}
		normalized = strings.ToLower(normalized)
		if first, exists := seen[normalized]; exists {
			errs = append(errs, invalidAt(emailPath, "duplicate email address already defined at "+pointerString(first)))
			continue
		}
		seen[normalized] = emailPath
		group.Emails = append(group.Emails, normalized)
	}
	rulesPath := path.AppendToken("rules")
	for i, rule := range raw.Rules {
		built, ruleErrs := buildSubjectRule(rule, rulesPath.AppendToken(strconv.Itoa(i)), channels)
		errs = append(errs, ruleErrs...)
		if len(ruleErrs) == 0 {
			group.Rules = append(group.Rules, built)
		}
	}
	if raw.Default != nil {
		defaultPath := path.AppendToken("default")
		targetErrs := validateChannelRefs(raw.Default.Channels, defaultPath.AppendToken("channels"), channels)
		errs = append(errs, targetErrs...)
		if len(targetErrs) == 0 {
			group.Default = &DeliveryTarget{Channels: slices.Clone(raw.Default.Channels), Attachments: raw.Default.Attachments}
		}
	}
	if len(raw.Rules) == 0 && raw.Default == nil {
		errs = append(errs, invalidAt(path, "must define at least one rule or a default target"))
	}
	return group, errs
}

func buildSubjectRule(raw rawSubjectRule, path jsontext.Pointer, channels map[string]jsontext.Value) (SubjectRule, []error) {
	rule := SubjectRule{Channels: slices.Clone(raw.Channels), Attachments: raw.Attachments}
	errs := make([]error, 0, 3)
	matchPath := path.AppendToken("subject_match")
	if raw.SubjectMatch == "" {
		errs = append(errs, invalidAt(matchPath, "must not be empty"))
	} else if compiled, err := regexp.Compile(raw.SubjectMatch); err != nil {
		errs = append(errs, invalidAt(matchPath, "invalid regular expression ("+regexErrorCode(err)+")"))
	} else {
		rule.MatchRegex = compiled
	}
	errs = append(errs, validateChannelRefs(raw.Channels, path.AppendToken("channels"), channels)...)
	return rule, errs
}

func regexErrorCode(err error) string {
	if syntaxErr, ok := errors.AsType[*syntax.Error](err); ok {
		return string(syntaxErr.Code)
	}
	return "invalid expression"
}

func validateChannelRefs(refs []string, path jsontext.Pointer, channels map[string]jsontext.Value) []error {
	errs := make([]error, 0, len(refs))
	if len(refs) == 0 {
		return append(errs, invalidAt(path, "must not be empty"))
	}
	seen := make(map[string]struct{}, len(refs))
	for i, ref := range refs {
		refPath := path.AppendToken(strconv.Itoa(i))
		if _, exists := seen[ref]; exists {
			errs = append(errs, invalidAt(refPath, "duplicate channel reference"))
			continue
		}
		seen[ref] = struct{}{}
		if _, ok := channels[ref]; !ok {
			errs = append(errs, invalidAt(refPath, "unknown channel reference"))
		}
	}
	return errs
}

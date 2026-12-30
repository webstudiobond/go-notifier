package config

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
)

var strictDecodeOptions = []json.Options{json.RejectUnknownMembers(true)}

type rawConfig struct {
	SMTP     *rawSMTP
	Channels map[string]jsontext.Value
	Routing  []rawRouteGroup
}

type rawSMTP struct {
	Backup  *rawAccount
	Primary *rawAccount
}

type rawAccount struct {
	Host     string
	Mail     string
	Password string
	Port     int
}

type rawRouteGroup struct {
	Default *rawDeliveryTarget
	Emails  []string
	Rules   []rawSubjectRule
}

type rawSubjectRule struct {
	SubjectMatch string
	Channels     []string
	Attachments  bool
}

type rawDeliveryTarget struct {
	Channels    []string
	Attachments bool
}

type wireConfig struct {
	SMTP     jsontext.Value `json:"smtp"`
	Channels jsontext.Value `json:"channels"`
	Routing  jsontext.Value `json:"routing"`
}

type wireSMTP struct {
	Primary jsontext.Value `json:"primary"`
	Backup  jsontext.Value `json:"backup"`
}

type wireAccount struct {
	Host     jsontext.Value `json:"host"`
	Port     jsontext.Value `json:"port"`
	Mail     jsontext.Value `json:"mail"`
	Password jsontext.Value `json:"password"`
}

type wireRouteGroup struct {
	Emails  jsontext.Value `json:"emails"`
	Rules   jsontext.Value `json:"rules"`
	Default jsontext.Value `json:"default"`
}

type wireSubjectRule struct {
	SubjectMatch jsontext.Value `json:"subject_match"`
	Channels     jsontext.Value `json:"channels"`
	Attachments  jsontext.Value `json:"attachments"`
}

type wireDeliveryTarget struct {
	Channels    jsontext.Value `json:"channels"`
	Attachments jsontext.Value `json:"attachments"`
}

func decodeConfig(data []byte) (*rawConfig, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("configuration file is empty")
	}
	root := jsontext.Value(trimmed)
	if kind := root.Kind(); kind != jsontext.KindBeginObject && kind != jsontext.KindInvalid {
		return nil, invalidAt(documentRoot, "expected a JSON object")
	}
	wire, err := decodeObject[wireConfig](root, documentRoot)
	if err != nil {
		return nil, err
	}
	raw := &rawConfig{}
	if !isAbsent(wire.SMTP) {
		smtp, smtpErr := decodeSMTP(wire.SMTP)
		if smtpErr != nil {
			return nil, smtpErr
		}
		raw.SMTP = smtp
	}
	if !isAbsentOrNull(wire.Channels) {
		if channelsErr := json.Unmarshal(wire.Channels, &raw.Channels, strictDecodeOptions...); channelsErr != nil {
			return nil, translateDecodeError(channelsPath, channelsErr)
		}
	}
	if !isAbsentOrNull(wire.Routing) {
		routing, routingErr := decodeList[rawRouteGroup](wire.Routing, routingPath, decodeRouteGroup)
		if routingErr != nil {
			return nil, routingErr
		}
		raw.Routing = routing
	}
	return raw, nil
}

func decodeSMTP(value jsontext.Value) (*rawSMTP, error) {
	wire, err := decodeObject[wireSMTP](value, smtpPath)
	if err != nil {
		return nil, err
	}
	smtp := &rawSMTP{}
	if !isAbsent(wire.Primary) {
		primary, primaryErr := decodeAccount(wire.Primary, smtpPath.AppendToken("primary"))
		if primaryErr != nil {
			return nil, primaryErr
		}
		smtp.Primary = &primary
	}
	if !isAbsentOrNull(wire.Backup) {
		backup, backupErr := decodeAccount(wire.Backup, smtpPath.AppendToken("backup"))
		if backupErr != nil {
			return nil, backupErr
		}
		smtp.Backup = &backup
	}
	return smtp, nil
}

func decodeAccount(value jsontext.Value, path jsontext.Pointer) (rawAccount, error) {
	wire, err := decodeObject[wireAccount](value, path)
	if err != nil {
		return rawAccount{}, err
	}
	account := rawAccount{}
	if account.Host, err = decodeRequired[string](wire.Host, path.AppendToken("host")); err != nil {
		return rawAccount{}, err
	}
	if account.Port, err = decodeRequired[int](wire.Port, path.AppendToken("port")); err != nil {
		return rawAccount{}, err
	}
	if account.Mail, err = decodeRequired[string](wire.Mail, path.AppendToken("mail")); err != nil {
		return rawAccount{}, err
	}
	if account.Password, err = decodeRequired[string](wire.Password, path.AppendToken("password")); err != nil {
		return rawAccount{}, err
	}
	return account, nil
}

func decodeRouteGroup(value jsontext.Value, path jsontext.Pointer) (rawRouteGroup, error) {
	wire, err := decodeObject[wireRouteGroup](value, path)
	if err != nil {
		return rawRouteGroup{}, err
	}
	group := rawRouteGroup{}
	if group.Emails, err = decodeList[string](wire.Emails, path.AppendToken("emails"), decodeRequired[string]); err != nil {
		return rawRouteGroup{}, err
	}
	if !isAbsent(wire.Rules) {
		if group.Rules, err = decodeList[rawSubjectRule](wire.Rules, path.AppendToken("rules"), decodeSubjectRule); err != nil {
			return rawRouteGroup{}, err
		}
	}
	if !isAbsentOrNull(wire.Default) {
		target, targetErr := decodeDeliveryTarget(wire.Default, path.AppendToken("default"))
		if targetErr != nil {
			return rawRouteGroup{}, targetErr
		}
		group.Default = &target
	}
	return group, nil
}

func decodeSubjectRule(value jsontext.Value, path jsontext.Pointer) (rawSubjectRule, error) {
	wire, err := decodeObject[wireSubjectRule](value, path)
	if err != nil {
		return rawSubjectRule{}, err
	}
	rule := rawSubjectRule{}
	if rule.SubjectMatch, err = decodeRequired[string](wire.SubjectMatch, path.AppendToken("subject_match")); err != nil {
		return rawSubjectRule{}, err
	}
	if rule.Channels, err = decodeList[string](wire.Channels, path.AppendToken("channels"), decodeRequired[string]); err != nil {
		return rawSubjectRule{}, err
	}
	if !isAbsent(wire.Attachments) {
		if rule.Attachments, err = decodeOptional[bool](wire.Attachments, path.AppendToken("attachments")); err != nil {
			return rawSubjectRule{}, err
		}
	}
	return rule, nil
}

func decodeDeliveryTarget(value jsontext.Value, path jsontext.Pointer) (rawDeliveryTarget, error) {
	wire, err := decodeObject[wireDeliveryTarget](value, path)
	if err != nil {
		return rawDeliveryTarget{}, err
	}
	target := rawDeliveryTarget{}
	if target.Channels, err = decodeList[string](wire.Channels, path.AppendToken("channels"), decodeRequired[string]); err != nil {
		return rawDeliveryTarget{}, err
	}
	if !isAbsent(wire.Attachments) {
		if target.Attachments, err = decodeOptional[bool](wire.Attachments, path.AppendToken("attachments")); err != nil {
			return rawDeliveryTarget{}, err
		}
	}
	return target, nil
}

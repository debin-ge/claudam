package resources

import "bytes"

// Parsed is a strictly decoded, validated resource. SpecBytes are the exact
// bytes received; the digest is computed over them, never over a re-encoding.
type Parsed struct {
	Envelope
	SpecDigest  string
	HostConfig  *HostConfigSpec
	Template    *TemplateSpec
	Tenant      *TenantSpec
	AccessPoint *AccessPointSpec
	Extra       any // spec of a registered extra kind (test builds only)
}

// ParseEnvelope strictly decodes and validates a resource envelope.
func ParseEnvelope(b []byte) (*Parsed, error) {
	var env Envelope
	if err := DecodeStrict(b, &env); err != nil {
		return nil, err
	}
	if env.APIVersion != APIVersion && env.APIVersion != LegacyAPIVersion {
		return nil, invalid("apiVersion", "must be %s or %s", APIVersion, LegacyAPIVersion)
	}
	if err := ValidateName(env.Kind, env.Metadata.Name); err != nil {
		return nil, err
	}
	if env.Metadata.Host == "" {
		return nil, invalid("metadata.host", "must not be empty")
	}
	if env.Metadata.Generation < 1 {
		return nil, invalid("metadata.generation", "must be positive")
	}
	return ParseSpec(env)
}

// ParseSpec strictly decodes and validates env.Spec. The spec must already
// be canonical: the control plane only sends canonical bytes.
func ParseSpec(env Envelope) (*Parsed, error) {
	canon, err := Canonicalize(env.Spec)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(canon, env.Spec) {
		return nil, invalid("spec", "spec bytes are not canonical JSON")
	}
	p := &Parsed{Envelope: env, SpecDigest: Digest(env.Spec)}
	switch env.Kind {
	case KindHostConfig:
		p.HostConfig = new(HostConfigSpec)
		if err := DecodeStrict(env.Spec, p.HostConfig); err != nil {
			return nil, prefixField(err, "spec")
		}
		err = ValidateHostConfig(env.Metadata.Name, p.HostConfig)
	case KindTemplate:
		p.Template = new(TemplateSpec)
		if err := DecodeStrict(env.Spec, p.Template); err != nil {
			return nil, prefixField(err, "spec")
		}
		err = ValidateTemplate(env.Metadata.Name, p.Template)
	case KindTenant:
		p.Tenant = new(TenantSpec)
		if err := DecodeStrict(env.Spec, p.Tenant); err != nil {
			return nil, prefixField(err, "spec")
		}
		err = ValidateTenant(env.Metadata.Name, p.Tenant)
	case KindAccessPoint:
		p.AccessPoint = new(AccessPointSpec)
		if err := DecodeStrict(env.Spec, p.AccessPoint); err != nil {
			return nil, prefixField(err, "spec")
		}
		err = ValidateAccessPoint(env.Metadata.Name, p.AccessPoint)
	default:
		ek, ok := Extra(env.Kind)
		if !ok {
			return nil, invalid("kind", "unknown kind %q", env.Kind)
		}
		p.Extra, err = ek.Decode(env.Spec)
	}
	if err != nil {
		return nil, prefixField(err, "spec")
	}
	return p, nil
}

func prefixField(err error, prefix string) error {
	if e, ok := AsError(err); ok {
		if f, ok := e.Details["field"].(string); ok && f != "" {
			e.Details["field"] = prefix + "." + f
		}
		e.Message = prefix + "." + e.Message
		return e
	}
	return err
}

// EncodeSpec produces canonical spec bytes from a typed spec. Only the
// control plane calls this; it stores and sends exactly these bytes.
func EncodeSpec(spec any) ([]byte, error) { return Canonicalize(spec) }

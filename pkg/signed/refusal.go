package signed

// Refusal says why a document was refused. Its text is a stable code; errors.Is finds it in an error of this package.
type Refusal string

func (r Refusal) Error() string { return string(r) }

// The refusals of Open, in the order of its steps.
const (
	// Malformed is a document that is no envelope, or whose payload lacks a part or has one out of its range.
	Malformed Refusal = "signed_malformed"
	// WrongType is a document of another kind than the one expected.
	WrongType Refusal = "signed_wrong_type"
	// WrongAlgorithm is any algorithm but ES256.
	WrongAlgorithm Refusal = "signed_wrong_algorithm"
	// KeyUnknown is a key that the issuer does not publish.
	KeyUnknown Refusal = "signed_key_unknown"
	// KeysUnavailable is a key set that could not be read, so nothing is known about the key.
	KeysUnavailable Refusal = "signed_keys_unavailable"
	// WrongSignature is a signature that the named key did not make over this content.
	WrongSignature Refusal = "signed_wrong_signature"
	// WrongVersion is a form of the payload that this package does not know.
	WrongVersion Refusal = "signed_wrong_version"
	// WrongIssuer is a document of another issuer.
	WrongIssuer Refusal = "signed_wrong_issuer"
	// WrongTenant is a document of another installation.
	WrongTenant Refusal = "signed_wrong_tenant"
	// WrongPerson is a document for another person, for nobody where a person is expected, or for a person where none is.
	WrongPerson Refusal = "signed_wrong_person"
	// WrongName is another document of the same product.
	WrongName Refusal = "signed_wrong_name"
	// FromTheFuture is a document made more than a minute after the present moment.
	FromTheFuture Refusal = "signed_from_the_future"
	// Expired is a document whose time is over.
	Expired Refusal = "signed_expired"
	// HeadMissing is a head that is absent or cannot be read. It never means that there is nothing to check.
	HeadMissing Refusal = "signed_head_missing"
	// Stale is a document that is not the current one.
	Stale Refusal = "signed_stale"
)

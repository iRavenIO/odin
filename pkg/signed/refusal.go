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

// The refusals of a device.
const (
	// MarkUnavailable is a mark that cannot be read or written, or does not fit what it stands for. It never means that
	// nothing was marked.
	MarkUnavailable Refusal = "signed_mark_unavailable"
	// OlderEpoch is a document of an epoch that the device or the issuer has left.
	OlderEpoch Refusal = "signed_older_epoch"
	// OlderSeq is a document with a lower seq than one that the device took.
	OlderSeq Refusal = "signed_older_seq"
	// OlderTime is a document with the seq of the marked one, but made before it.
	OlderTime Refusal = "signed_older_time"
	// WrongEpochKey is a document that names an epoch and is signed by another key than the one of that epoch.
	WrongEpochKey Refusal = "signed_wrong_epoch_key"
	// EpochEnded is a held document of an epoch whose key was stolen or lost, or that a backup ended. Nobody can say who
	// made it.
	EpochEnded Refusal = "signed_epoch_ended"
	// EpochUnpublished is a document of a higher epoch than the issuer publishes.
	EpochUnpublished Refusal = "signed_epoch_unpublished"
	// RefusedByRule is a document that the product's own rule refused. The error holds the rule's own.
	RefusedByRule Refusal = "signed_refused_by_rule"
	// NothingHeld is a person for whom the device never took a document.
	NothingHeld Refusal = "signed_nothing_held"
)

// The refusals of the walk over the epoch statements.
const (
	// ChainUnavailable is a list of statements that could not be read from the issuer.
	ChainUnavailable Refusal = "signed_chain_unavailable"
	// ChainMalformed is a list or a statement of another form.
	ChainMalformed Refusal = "signed_chain_malformed"
	// ChainWrongType is a signed thing in the list that is no epoch statement.
	ChainWrongType Refusal = "signed_chain_wrong_type"
	// ChainForeign is a statement of another issuer or installation.
	ChainForeign Refusal = "signed_chain_foreign"
	// ChainWrongSignature is a statement that its own key did not sign.
	ChainWrongSignature Refusal = "signed_chain_wrong_signature"
	// ChainOldKeyMissing is a planned change that the key trusted before did not sign.
	ChainOldKeyMissing Refusal = "signed_chain_old_key_missing"
	// ChainGap is a list whose epochs do not follow each other.
	ChainGap Refusal = "signed_chain_gap"
	// ChainWrongPrevious is a statement that does not follow the key of the step before.
	ChainWrongPrevious Refusal = "signed_chain_wrong_previous"
)

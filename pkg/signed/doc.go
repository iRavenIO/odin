// Package signed makes and checks documents that a product signs for a client. A checked document proves who signed
// it, for whom and until when, and that it is the current one. It proves nothing about what the content means, and it
// does not hide the content: whoever holds the document can read it.
//
// The document is an envelope: a JWS in the flattened JSON form (RFC 7515 section 7.2.2), signed with ES256. Seal makes
// one. Open checks one, step by step, and each step has a refusal of its own. The product's own checks of the body come
// after Open.
//
// The files that are not tests import the standard library only, so that a program on a device can use the package.
package signed

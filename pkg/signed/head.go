package signed

import "encoding/json/v2"

// Head is what a product publishes about the current state of one of its documents. The record may hold more members,
// which are the product's own.
type Head struct {
	Epoch, Seq int64
	// Kid names the one live key of the epoch. An older key can stay in the published key set for a while, and whoever
	// stole it could write the new epoch into an envelope.
	Kid string
}

// ReadHead reads a head from the record as the cache gave it. A record that is absent or has another form is
// HeadMissing.
func ReadHead(record []byte) (Head, error) {
	var h struct {
		V     int64  `json:"v"`
		Epoch int64  `json:"epoch"`
		Seq   *int64 `json:"seq"`
		Kid   string `json:"kid"`
	}
	if json.Unmarshal(record, &h) != nil || h.V != version || h.Epoch < 1 || h.Epoch > largest || h.Seq == nil || *h.Seq < 0 ||
		*h.Seq > largest || h.Kid == "" {
		return Head{}, HeadMissing
	}
	return Head{Epoch: h.Epoch, Seq: *h.Seq, Kid: h.Kid}, nil
}

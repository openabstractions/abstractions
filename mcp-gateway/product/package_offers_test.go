package product

import "testing"

// A models.json offer states its memory facts, its base offer and its
// measured runs, and the reader keeps each.
func TestPackageOfferCarriesItsMemoryFacts(t *testing.T) {
	raw := []byte(`{"offers":[{"model":"m","title":"M","engine":"e","modalities":["chat"],"license":"MIT",
"files":[{"role":"weights","name":"m.gguf","artifact":{"digest":"sha256:` + "0000000000000000000000000000000000000000000000000000000000000000" + `","size":1},
"sources":[{"scheme":"https","locator":"https://example.invalid/m.gguf"}]}],
"resources":{"kv_bytes_per_token":23936,"conversation_slots":2},"max_context":262144,"base_model":"n",
"timings":[{"size":"512x512","frames":25,"seconds":160}]}]}`)
	models, err := DecodePackageModels(raw)
	if err != nil {
		t.Fatal(err)
	}
	o := models.Offers[0]
	if o.Resources == nil || o.Resources.KvBytesPerToken == nil || *o.Resources.KvBytesPerToken != 23936 ||
		o.Resources.ConversationSlots == nil || *o.Resources.ConversationSlots != 2 ||
		o.MaxContext == nil || *o.MaxContext != 262144 || o.BaseModel != "n" ||
		len(o.Timings) != 1 || o.Timings[0].Seconds != 160 {
		t.Fatalf("offer %+v", o)
	}
}

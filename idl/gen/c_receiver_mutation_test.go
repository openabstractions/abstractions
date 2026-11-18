package main

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestCReceiverLoanMutationsAgreeWithGo mutates the receive corpus's loans
// part by part, as a lender that lies would: device parts with boundary
// offsets and lengths, reordered, repeated and dropped parts, other
// deliveries, handle types and handle values. The C and Go receivers must
// answer alike, and every loan they accept must hold STO-N7 as an
// independent reading of the document states it: each device part lies
// inside its role's mapping part, after and apart from that role's earlier
// device parts. OA_RECEIVE_MUTATIONS sets the count (default 2000); the
// seed is fixed, so a failure repeats.
func TestCReceiverLoanMutationsAgreeWithGo(t *testing.T) {
	n := 2000
	if s := os.Getenv("OA_RECEIVE_MUTATIONS"); s != "" {
		v, err := strconv.Atoi(s)
		if err != nil || v < 1 {
			t.Fatalf("OA_RECEIVE_MUTATIONS=%q", s)
		}
		n = v
	}
	var seeds []map[string]any
	corpus := corpusCases(t, filepath.Join("testdata", "c", "loan", "receive"))
	names := make([]string, 0, len(corpus))
	for name := range corpus {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		var doc map[string]any
		if json.Unmarshal(corpus[name], &doc) == nil {
			if _, ok := doc["parts"].([]any); ok {
				seeds = append(seeds, doc)
			}
		}
	}
	if len(seeds) < 30 {
		t.Fatalf("%d loan seeds", len(seeds))
	}
	// The independent reading refuses what the generated check refuses.
	for _, name := range names {
		if strings.HasPrefix(name, "bad_value.device-") && breaksDeviceSpans(corpus[name]) == "" {
			t.Fatalf("the STO-N7 reading accepts %s", name)
		}
		if strings.HasPrefix(name, "accept.device-") {
			if why := breaksDeviceSpans(corpus[name]); why != "" {
				t.Fatalf("the STO-N7 reading refuses %s: %s", name, why)
			}
		}
	}
	d := startCReceiveDiff(t, loanDefinition(t))
	rng := rand.New(rand.NewSource(20261124))
	accepted, refused := 0, map[string]int{}
	for i := 0; i < n; i++ {
		doc := cloneDoc(seeds[rng.Intn(len(seeds))])
		for k := 1 + rng.Intn(3); k > 0; k-- {
			mutateLoan(rng, doc)
		}
		input, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		got := d.both(t, fmt.Sprintf("mutation %d", i), input)
		if strings.HasPrefix(got, "ok ") {
			accepted++
			if why := breaksDeviceSpans(input); why != "" {
				t.Fatalf("mutation %d: both receivers accepted a loan that breaks STO-N7 (%s): %s", i, why, clip(input))
			}
			continue
		}
		if f := strings.Fields(got); len(f) > 1 {
			refused[f[1]]++
		}
	}
	t.Logf("%d mutations: %d accepted, refused %v", n, accepted, refused)
	if out := os.Getenv("OA_RECEIVE_MUTATIONS_OUT"); out != "" {
		if err := os.WriteFile(out, []byte(fmt.Sprintf("%d mutations: %d accepted, refused %v\n", n, accepted, refused)), 0o600); err != nil {
			t.Error(err)
		}
	}
}

func cloneDoc(doc map[string]any) map[string]any {
	b, _ := json.Marshal(doc)
	var out map[string]any
	json.Unmarshal(b, &out)
	return out
}

// boundaries are the numbers a lying lender would try.
var boundaries = []any{
	float64(0), float64(1), float64(-1), float64(1023), float64(1024), float64(2047), float64(2048), float64(4095),
	float64(4096), float64(4097), json.Number("9223372036854775807"), json.Number("9223372036854775806"),
	json.Number("-9223372036854775808"), json.Number("4611686018427387904"), json.Number("18446744073709551615"),
	float64(math.MaxInt32), float64(math.MaxUint32), "1024", nil, true,
}

func mutateLoan(rng *rand.Rand, doc map[string]any) {
	parts, _ := doc["parts"].([]any)
	if len(parts) == 0 {
		doc["parts"] = []any{}
		return
	}
	i := rng.Intn(len(parts))
	p, _ := parts[i].(map[string]any)
	switch rng.Intn(12) {
	case 0, 1, 2:
		if p != nil {
			p[[]string{"offset", "length", "handle"}[rng.Intn(3)]] = boundaries[rng.Intn(len(boundaries))]
		}
	case 3:
		if p != nil {
			p["delivery"] = []string{"mapping", "device", "bytes", "promise", "Device", ""}[rng.Intn(6)]
		}
	case 4:
		if p != nil {
			p["device"] = []string{"vk_nt", "vk_fd", "dmabuf", "metal_shared", "vk-nt", ""}[rng.Intn(6)]
		}
	case 5:
		if p != nil {
			delete(p, []string{"device", "backing", "offset", "length", "role", "writable"}[rng.Intn(6)])
		}
	case 6:
		if p != nil {
			p["role"] = []string{"weights", "projector", "weights.config", "Weights", "template"}[rng.Intn(5)]
		}
	case 7:
		j := rng.Intn(len(parts))
		parts[i], parts[j] = parts[j], parts[i]
	case 8:
		parts = append(parts, cloneAny(parts[i]))
	case 9:
		parts = append(parts[:i], parts[i+1:]...)
	case 10:
		// A device part next to the one chosen: shifted by a boundary amount.
		if p != nil {
			q, _ := cloneAny(p).(map[string]any)
			q["delivery"], q["device"] = "device", "vk_nt"
			delete(q, "backing")
			if off, ok := p["offset"].(float64); ok {
				q["offset"] = off + []float64{-1, 0, 1, 1024, 4096}[rng.Intn(5)]
			}
			parts = append(parts, q)
		}
	case 11:
		if p != nil {
			p["writable"] = rng.Intn(2) == 0
		}
	}
	doc["parts"] = parts
}

func cloneAny(v any) any {
	b, _ := json.Marshal(v)
	var out any
	json.Unmarshal(b, &out)
	return out
}

// breaksDeviceSpans reads STO-N7 from the document itself, apart from the
// generated check: "" when it holds.
func breaksDeviceSpans(input []byte) string {
	var doc struct {
		Parts []struct {
			Role     string `json:"role"`
			Delivery string `json:"delivery"`
			Offset   int64  `json:"offset"`
			Length   int64  `json:"length"`
		} `json:"parts"`
	}
	if err := json.Unmarshal(input, &doc); err != nil {
		return "unreadable: " + err.Error()
	}
	mapping := map[string]int64{}
	for _, p := range doc.Parts {
		if p.Delivery == "mapping" {
			if _, seen := mapping[p.Role]; !seen {
				mapping[p.Role] = p.Length
			}
		}
	}
	end := map[string]int64{}
	for i, p := range doc.Parts {
		if p.Delivery != "device" {
			continue
		}
		m, ok := mapping[p.Role]
		switch {
		case !ok:
			return fmt.Sprintf("device part %d has no mapping", i)
		case p.Offset < 0 || p.Length <= 0 || p.Length > m || p.Offset > m-p.Length:
			return fmt.Sprintf("device part %d lies outside its mapping", i)
		case p.Offset < end[p.Role]:
			return fmt.Sprintf("device part %d overlaps or descends", i)
		}
		end[p.Role] = p.Offset + p.Length
	}
	return ""
}

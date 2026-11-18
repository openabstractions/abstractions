//go:build windows

package main

import "sync"

// aloneJourneys use a resource every journey would share: the graphics card
// (the cold model journeys and the real picture engine) or a volume's free
// space (J-NAS). They run one at a time after the others.
var aloneJourneys = map[string]bool{"J-COLD-CHAT": true, "J-PIC-COLD": true, "J-NAS": true}

// runJourneys runs picked with at most parallel of them at once, each in its
// own isolated runtime, then the alone journeys one by one. report gets each
// result as it ends; the returned results keep picked's order.
func runJourneys(picked []journey, parallel int, run func(journey) result, report func(result)) []result {
	if parallel < 1 {
		parallel = 1
	}
	results := make([]result, len(picked))
	var mu sync.Mutex
	done := func(i int, r result) {
		mu.Lock()
		defer mu.Unlock()
		results[i] = r
		report(r)
	}
	slots := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, j := range picked {
		if parallel > 1 && aloneJourneys[j.name] {
			continue
		}
		if parallel == 1 {
			done(i, run(j))
			continue
		}
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			done(i, run(j))
		}()
	}
	wg.Wait()
	if parallel > 1 {
		for i, j := range picked {
			if aloneJourneys[j.name] {
				done(i, run(j))
			}
		}
	}
	return results
}

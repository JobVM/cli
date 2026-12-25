// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import "sync"

// togetherLimit is the most calls of f that together runs at the same time.
const togetherLimit = 8

// together calls f(0) to f(n-1), togetherLimit at the same time, and waits
// for the end of all calls. Each call writes only to its own index, so the
// caller joins the results in a fixed order.
func together(n int, f func(i int)) {
	if n == 1 {
		f(0)
		return
	}
	sem := make(chan struct{}, togetherLimit)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var broke any
	for i := range n {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			// A panic in a goroutine stops the process. The caller has the
			// guard, so it gets the panic.
			defer func() {
				if p := recover(); p != nil {
					mu.Lock()
					broke = p
					mu.Unlock()
				}
			}()
			f(i)
		}()
	}
	wg.Wait()
	if broke != nil {
		panic(broke)
	}
}

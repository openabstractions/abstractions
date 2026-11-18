package main

import (
	"sync/atomic"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// listedApplications are the descriptors of the last applications@2 page the
// Panel read, which DisplayTitle's Shared fact compares against.
var listedApplications atomic.Pointer[[]fwire.ApplicationDescriptor]

// noteListedApplications keeps page's descriptors as the registered apps.
func noteListedApplications(page fwire.ApplicationPage) {
	all := make([]fwire.ApplicationDescriptor, 0, len(page.Applications))
	for _, entry := range page.Applications {
		all = append(all, entry.Descriptor)
	}
	listedApplications.Store(&all)
}

// registeredDescriptors are the descriptors noteListedApplications kept last.
func registeredDescriptors() []fwire.ApplicationDescriptor {
	if all := listedApplications.Load(); all != nil {
		return *all
	}
	return nil
}

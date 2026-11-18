package main

import "runtime"

// runtimeAppEndpoints is every listener name a runtime with options serves,
// the exact names its constructors serve. Box admission on Windows admits a
// box at each, which changes no rights decision, and engine check's runtime
// compares them with the installed runtime's (engineCheckEndpoints).
func runtimeAppEndpoints(options runtimeFlags) ([]string, error) {
	var endpoints []string
	add := func(endpoint string, err error) error {
		if err != nil {
			return err
		}
		for _, existing := range endpoints {
			if existing == endpoint {
				return nil
			}
		}
		endpoints = append(endpoints, endpoint)
		return nil
	}
	for _, item := range []struct {
		value, service string
		enabled        bool
	}{
		{options.endpoint, "runtime-v1", true}, {options.logEndpoint, "logging-v1", true},
		{options.configEndpoint, "config-v1", true}, {options.jobEndpoint, "job-acceptance-v1", !options.withoutJobs || options.jobRoot != ""},
	} {
		if !item.enabled {
			continue
		}
		if item.value != "" {
			if err := add(item.value, nil); err != nil {
				return nil, err
			}
		} else if err := add(options.defaultEndpoint(item.service)); err != nil {
			return nil, err
		}
	}
	if !options.withoutModels {
		if err := add(runtimeModelEndpoint(options)); err != nil {
			return nil, err
		}
	}
	credentials, rights, _, err := credentialsEndpoints(options)
	if err != nil {
		return nil, err
	}
	for _, endpoint := range []string{credentials, rights} {
		if err := add(endpoint, nil); err != nil {
			return nil, err
		}
	}
	for _, derive := range []func(runtimeFlags) (string, error){inferenceEndpoint, inferenceRemoteEndpoint, asksEndpoint, runtimeRouterEndpoint, resourceTableEndpoint,
		registryEndpoint, lendingEndpoint, runtimeApplicationsEndpoint, runtimeContentEndpoint} {
		if err := add(derive(options)); err != nil {
			return nil, err
		}
	}
	if runtime.GOOS == "windows" {
		if err := add(runtimeOpenCodeMessagesEndpoint(options)); err != nil {
			return nil, err
		}
	}
	return endpoints, nil
}

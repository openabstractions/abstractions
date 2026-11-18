// Every JavaScript test file imports this module first, however it is
// started. A process with no ABSTRACTION_RUNTIME_ENDPOINT gets an endpoint no
// runtime serves, and the programs it starts inherit it, so no test reaches
// or starts the OpenAbstractions installed on this computer. A test that
// starts its own runtime sets the variable to that runtime. A variable that
// names the installed runtime stops the test. The installed-product check
// and the Sandbox lanes set OA_TEST_ALLOW_INSTALLED_RUNTIME=1 to use it.
import {tmpdir} from 'node:os';
import {join} from 'node:path';

export const installedRuntimeSentence = 'This test would reach the OpenAbstractions installed on this computer. '
  + 'Tests use an endpoint no runtime serves, or start their own runtime and name it in ABSTRACTION_RUNTIME_ENDPOINT.';

/** The endpoint name no runtime serves, for this process tree. */
export function unservedTestEndpoint(platform = process.platform, pid = process.pid) {
  const name = `oa-test-unserved-${pid}`;
  return platform === 'win32' ? `\\\\.\\pipe\\${name}` : join(tmpdir(), name + '.sock');
}

/** True for the installed per-account or per-machine runtime endpoint, and for
 * OA_TEST_INSTALLED_ENDPOINT, a stand-in the isolation proof treats as it. */
export function installedRuntimeEndpoint(endpoint) {
  const also = process.env.OA_TEST_INSTALLED_ENDPOINT;
  return /(^|[\\/])openabstractions-(user|machine)-.*runtime/i.test(String(endpoint ?? ''))
    || Boolean(also) && endpoint === also;
}

const current = process.env.ABSTRACTION_RUNTIME_ENDPOINT;
if (process.env.OA_TEST_ALLOW_INSTALLED_RUNTIME !== '1') {
  if (!current) process.env.ABSTRACTION_RUNTIME_ENDPOINT = unservedTestEndpoint();
  else if (installedRuntimeEndpoint(current)) throw new Error(`${installedRuntimeSentence} (${current})`);
}

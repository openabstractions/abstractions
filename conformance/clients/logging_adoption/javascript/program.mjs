// A JavaScript application adopts logging in one line and writes or crashes.
//
//   program.mjs write <endpoint>   start('adopt-javascript'), log one info record
//                                  'first record from javascript' with
//                                  language=javascript and one console.info
//                                  line 'console record from javascript',
//                                  close, exit 0 once the records were written
//   program.mjs crash <endpoint>   start('adopt-javascript'), then force_crash()
//                                  throws Error('forced crash from javascript')
//
// The endpoint is the runtime's resolver endpoint, reached through the
// test-only PipeTestConnector, which verifies no server identity. The program
// never reaches an installed runtime.
import {Machine} from '../../../../openabstractions-flat/abstraction-facade/javascript/index.js';
import {start} from '../../../../openabstractions-flat/abstraction-facade/javascript/logging.js';
import {PipeTestConnector} from '../../js_services/pipe_connector.mjs';

const [mode, endpoint] = process.argv.slice(2);
if (!['write', 'crash'].includes(mode) || !endpoint) {
  console.log('program.mjs write|crash <endpoint>');
  process.exit(mode === '--help' ? 0 : 2);
}

function force_crash() {
  throw new Error('forced crash from javascript');
}

const log = await start('adopt-javascript', {machine: new Machine(endpoint, {connector: new PipeTestConnector(), timeout: 10000})});
if (mode === 'crash') force_crash();
log.info('first record from javascript', {language: 'javascript'});
console.info('console record from javascript');
const counts = await log.close(10000);
if (counts.written < 1 || counts.dropped || counts.failed) {
  console.error(`adopt-javascript: record not written: ${JSON.stringify(counts)}`);
  process.exit(1);
}

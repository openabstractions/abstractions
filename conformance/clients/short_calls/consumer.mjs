// Makes every case of abstraction-inference/testdata/short-calls.json through
// the generated JavaScript short calls (inference and asks) and embed@1 client at the stand-in's
// endpoint, over the Node-API addon of the shared abstraction_ipc library, and
// prints one CASE line per case (the cases file's "about" says how).
//
//   consumer.mjs <cases.json> <endpoint>
//
// ABSTRACTION_IPC_NODE names the built .node addon. The runner copies this file
// beside a node_modules whose @openabstractions packages link to the source
// packages, and runs it with --preserve-symlinks, so the packages import each
// other by name as installed packages do.
import {readFileSync} from 'node:fs';
import {FrameError, FrameTransport, Status} from '@openabstractions/ipc';
import {
  EmbedderClient, ImageMode, PartKind, Role, SpeechFormat, TimestampMode, newChatContentV4, newChatInputPart, newChatMessage,
  newEmbedRequest, newImageRequestContent, newImageRequestV2, newRequestV4, newSpeechRequest, newTranscriptionRequest,
} from '@openabstractions/inference/protocol';
import {Answer, Picture, Speak, StepError, Transcribe} from '@openabstractions/inference/recipes';
import {AwaitPermission, StepError as AsksStepError} from '@openabstractions/asks/recipes';

const [casesFile, endpoint] = process.argv.slice(2);
if (!casesFile || !endpoint) {
  console.log('consumer.mjs <cases.json> <endpoint>');
  process.exit(casesFile === '--help' ? 0 : 2);
}

const text = (c) => (c.text_bytes ? 'a'.repeat(c.text_bytes) : c.text ?? '');

async function run(c) {
  const abort = new AbortController();
  const timer = c.cancel_after_ms ? setTimeout(() => abort.abort(), c.cancel_after_ms) : null;
  const transport = new FrameTransport(endpoint, {timeout: 20000, cancellation: abort.signal});
  const observed = {};
  try {
    if (c.call === 'Answer') {
      const request = newRequestV4();
      Object.assign(request.identity, {key: 'case-' + c.model.replaceAll('/', '-'), historyEpoch: 'stand-in'});
      request.target.model = c.model;
      const part = Object.assign(newChatInputPart(), {kind: PartKind.Text, text: text(c)});
      request.content = Object.assign(newChatContentV4(), {messages: [Object.assign(newChatMessage(), {role: Role.User, parts: [part]})]});
      const out = await Answer({chatV4: transport}, {request});
      observed.answer = out.parts.map((p) => p.text).join('');
      observed.parts = out.parts.length;
      if (out.result) observed.outcome = String(out.result.outcome);
    } else if (c.call === 'Picture') {
      const request = newImageRequestV2();
      request.target.model = c.model;
      request.content = Object.assign(newImageRequestContent(), {mode: ImageMode.Generate, prompt: text(c), size: 'auto', count: 1n});
      const out = await Picture({imageV2: transport}, {request});
      observed.images = out.images.length;
      if (out.reply) observed.outcome = String(out.reply.outcome);
    } else if (c.call === 'Speak') {
      const request = Object.assign(newSpeechRequest(), {model: c.model, voice: 'stand-in', text: text(c), format: SpeechFormat.Wav});
      const out = await Speak({speech: transport}, {request});
      observed.audio = Buffer.concat(out.chunks.map((chunk) => Buffer.from(chunk.data))).toString('utf8');
      observed.chunks = out.chunks.length;
      if (out.reply) observed.outcome = String(out.reply.outcome);
    } else if (c.call === 'Transcribe') {
      const request = Object.assign(newTranscriptionRequest(), {model: c.model, audioDigest: 'sha256:' + '0'.repeat(64),
        mediaType: 'audio/wav', timestamps: TimestampMode.Segment});
      const out = await Transcribe({transcription: transport}, {request});
      observed.transcript = out.segments.map((s) => s.text).join('');
      observed.segments = out.segments.length;
      if (out.reply) observed.outcome = String(out.reply.outcome);
    } else if (c.call === 'Embed') {
      const out = await new EmbedderClient(transport).embed(Object.assign(newEmbedRequest(), {model: c.model, inputs: c.inputs}));
      Object.assign(observed, {vectors: out.vectors.length, dimensions: Number(out.dimensions), outcome: String(out.outcome)});
    } else if (c.call === 'AwaitPermission') {
      // The model names the question; "-" names none.
      const out = await AwaitPermission({permissionApplication: transport}, {question: c.model === '-' ? '' : c.model});
      observed.state = String(out.state);
    } else {
      throw new Error('the case names call ' + c.call);
    }
  } catch (error) {
    observed.failed = true;
    observed.cause = String(error?.message ?? error);
    let cause = error;
    if (error instanceof StepError || error instanceof AsksStepError) {
      if (error.reason) observed.cause = error.reason;
      cause = error.error;
    }
    if (cause instanceof FrameError && cause.status === Status.Cancelled) observed.cancelled = true;
    if (cause instanceof FrameError && cause.status === Status.TooLarge) observed.too_large = true;
  } finally {
    if (timer) clearTimeout(timer);
  }
  return observed;
}

const sorted = (o) => Object.fromEntries(Object.keys(o).sort().map((k) => [k, o[k]]));
for (const c of JSON.parse(readFileSync(casesFile, 'utf8')).cases) {
  process.stdout.write(`CASE\t${c.name}\t${JSON.stringify(sorted(await run(c)))}\n`);
}

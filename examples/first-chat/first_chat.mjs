// First chat call through OpenAbstractions' OpenAI-compatible address.
//
//   node first_chat.mjs [model] [prompt]
//
// OPENAI_BASE_URL is the address the Panel shows (default
// http://127.0.0.1:8793/v1) and OPENAI_API_KEY any text (default oa). With no
// model named, the first model the address lists answers. Node.js 18 or newer;
// no packages.
const base = (process.env.OPENAI_BASE_URL || 'http://127.0.0.1:8793/v1').replace(/\/$/, '');
const key = process.env.OPENAI_API_KEY || 'oa';

async function call(path, body) {
  const reply = await fetch(base + path, {
    method: body ? 'POST' : 'GET',
    headers: {Authorization: `Bearer ${key}`, 'Content-Type': 'application/json'},
    body: body ? JSON.stringify(body) : undefined,
  });
  if (!reply.ok) {
    console.error(`${path} ${reply.status}: ${await reply.text()}`);
    process.exit(1);
  }
  return reply.json();
}

const models = (await call('/models')).data.map((m) => m.id);
const model = process.argv[2] || models[0];
if (!model) {
  console.error("No model is served yet. Add one on the Panel's Models page.");
  process.exit(1);
}
const prompt = process.argv[3] || 'Say hello in five words.';
const reply = await call('/chat/completions', {model, messages: [{role: 'user', content: prompt}]});
console.log(reply.choices[0].message.content);

"""First chat call through OpenAbstractions' OpenAI-compatible address.

    python first_chat.py [model] [prompt]

OPENAI_BASE_URL is the address the Panel shows (default
http://127.0.0.1:8793/v1) and OPENAI_API_KEY any text (default oa). With no
model named, the first model the address lists answers. Only the standard
library is used.
"""
import json
import os
import sys
import urllib.error
import urllib.request

BASE = os.environ.get("OPENAI_BASE_URL", "http://127.0.0.1:8793/v1").rstrip("/")
KEY = os.environ.get("OPENAI_API_KEY", "oa")


def call(path, body=None):
    request = urllib.request.Request(BASE + path, data=None if body is None else json.dumps(body).encode(),
                                     headers={"Authorization": "Bearer " + KEY, "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(request) as reply:
            return json.load(reply)
    except urllib.error.HTTPError as error:
        sys.exit("%s %d: %s" % (path, error.code, error.read().decode(errors="replace")))


models = [m["id"] for m in call("/models")["data"]]
model = sys.argv[1] if len(sys.argv) > 1 else (models or [""])[0]
if not model:
    sys.exit("No model is served yet. Add one on the Panel's Models page.")
prompt = sys.argv[2] if len(sys.argv) > 2 else "Say hello in five words."
reply = call("/chat/completions", {"model": model, "messages": [{"role": "user", "content": prompt}]})
print(reply["choices"][0]["message"]["content"])

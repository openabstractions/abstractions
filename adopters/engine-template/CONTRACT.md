# OpenAbstractions engine template: contract

These rules add to the provider kit contract
(`abstraction-provider-kit/CONTRACT.md`). Everything else follows the kit.

- **ET1 Provider.** The program is `engine-template-provider`. It declares
  the provider `engine-template` with chat and speech, and serves the
  package root it sits in. A root whose `oa-engine.json` differs from the
  manifest built into the provider is refused.
- **ET2 Engine.** The engine is `engine-template.exe` with its model file
  `engine-template-words.txt` beside it. It serves
  `abstraction.inference/chat@3` and `abstraction.inference/speech@1` on the
  one channel it inherits, passed as `--endpoint oa-endpoint:<N>`.
- **ET3 Setting.** The setting `mood` reaches the engine as `--mood plain`
  or `--mood loud`. Any other value ends the engine with a message on
  standard error.

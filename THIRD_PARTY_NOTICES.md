# SignSide credits

This Go backend implements the HTTP API from the team’s [original SignSide project](https://github.com/rshdhere/avatar-sign).

Copyright 2026 rshdhere, durgeshbg, MidNight91119, PoonamMehan, xhxaidi.

The [Apache License, Version 2.0](LICENSES/Apache-2.0.txt) applies to material copied or adapted from the original project, including the following.

- `dictionary.json` reproduces the procedural sign inventory credited to Hasan in the [upstream sign assets](https://github.com/rshdhere/avatar-sign/tree/0ad9566a388f2b38ecb8ee3c9719b6e9df66da3e/packages/sign-assets).
- `internal/gloss/prompt.go` and `internal/gloss/words.go` adapt the original gloss prompts and vocabulary rules to Go.
- `testdata/parity.json` includes samples generated from the original implementation, including prompt text, so the Go behavior can be checked against it.

The [MIT license](LICENSE) covers Ayush Bhagwat’s original contributions to this rewrite.

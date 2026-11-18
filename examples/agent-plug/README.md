# OpenAbstractions reference agent plug

The reference plug connects an AI agent program to OpenAbstractions
messaging. `contract_test.go` runs the plug contract against it.

On Linux, OpenAbstractions accepts a plug that registers itself only from a folder that only root can change, such as `/opt/<your-plug>/`. Install the build there with `sudo` to try it.

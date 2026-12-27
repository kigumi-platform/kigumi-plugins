# Security

## Report a vulnerability

Please don't open a public issue. Report it privately on GitHub: open the repository's **Security** tab and choose **Report a vulnerability**. Only the maintainers can see the report.

Tell us:

- the plugin, and the version from `kigumi version`
- how you run it: beside kigumi, in a container or on Kubernetes
- the steps that show the problem, and what someone could do with it

Leave out real passwords, tokens and other people's data. If a secret of yours was exposed, replace it first.

A problem in kigumi itself goes to the [kigumi](https://kigumi.sadman.xyz/kigumi) repository. If you aren't sure which one it is, report it here.

## What happens next

We confirm the problem and tell you what we found. Once a fix is released, we publish an advisory with the affected versions. It names you if you want that.

Please keep the problem private until the fix is out.

## Versions that get fixes

Security fixes go into the latest release. Upgrade to it to get them.

## The examples are for trying things out

The demo has passwords that everyone can read. Never use its users, keys or settings for a kigumi that others can reach.

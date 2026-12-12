# 0002 · Validate settings before binding the listener

Accepted for iteration 0.

Use one typed YAML document and explicit environment overrides. Decode strictly to catch typos, apply overrides, then validate the effective values before accepting traffic. Keep the checked-in example runnable on loopback and copy only that file into the image.

Changes require restarting the process. Each new setting needs a validation rule, an example and tests. Keep secrets outside committed files.

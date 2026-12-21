+ [router] 1589 operations newly modeled by AWS are recognised.
  spanning 25 services new to the corpus.
  a signed request to one reaches a protocol-correct `501` in that service's own error envelope, instead of the S3 fallback's bucket-or-object answer
~ [router] the pinned AWS API models moved to 2026-12-18.
  136 operations AWS retired from its models are no longer claimed, 1022 operations changed protocol traits, 73 changed an HTTP or target binding and 72 path bindings changed which services share them
  An unclaimed operation goes back to the S3 fallback; a trait change moves the error envelope; a binding change moves which request shape reaches it;
  a shared binding skips the credential-scope check, having no single owner

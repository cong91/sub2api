# OpenAI-compatible image edit formats

By default, API-key image requests use upstream passthrough. An OpenAI-compatible
provider that requires JSON `images` to be an array of HTTPS URL strings can opt
in per account using **Image edit request format → URL array** in the OpenAI API
Key account create/edit form, or by setting this field in the account's `extra`
object via the admin account API:

```json
{"openai_image_edit_format":"url_array"}
```

This is an `extra` field, not a credential. Account update replaces `extra`;
read the existing account first and preserve its other `extra` fields when
sending the update. No database migration is required. Omit the field or set it
to `passthrough` to retain the default. This setting is not automatically
applied based on account ID, provider URL, or model name.

For JSON `/v1/images/edits`, each client `images` item must contain exactly one
`image_url` key holding an HTTPS URL. The adapter forwards those URLs as strings,
without fetching, hosting, or logging the images. It preserves other top-level
fields and model mapping. Image objects with additional fields and multipart
uploads are rejected rather than silently discarded. Provider support for mask,
streaming, multiple images, options, and each model is not implied by this
format setting; those requests can still be rejected upstream.

This does not translate quality, size, output formats, response bodies, or
billing. In particular, providers may require different parameters for different
models. It does not retry paid image operations. Configure a profile only after
verifying the provider contract and roll out through the normal CI and approval
process.

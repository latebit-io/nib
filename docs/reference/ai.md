# ai reference

What a caller of the `ai` module relies on, by package and symbol. The comments in the code say what each symbol does.

## ai/brand

No other package may hardcode "nib" in place of these strings. A knob only one package reads is declared in that package, built on [EnvPrefix].

- `EnvPrefix`: Must equal strings.ToUpper(Name) + "_".
- `OAuthOriginator`: Sent during the browser auth flow.
- `ConfigDir`: It is ".nib" in the person's home, or where [EnvConfigDir] says.

## ai/llm

- `NewAgentAPI`: When promptCaching is true, messages are annotated with cache_control breakpoints for Anthropic-style prompt caching. An empty effort omits the reasoning_effort field.
- `NewAnthropicAPI`: effort enables extended thinking: adaptive at that effort on current models, a mapped budget on pre-4.6 ones. An empty effort sends no thinking config.
- `AnthropicKeyAuth.Authenticate`: Skips the header if the key is empty.
- `AnthropicAPI.ListModels`: The call validates auth.
- `Auth.Authenticate`: The context cancels token refresh operations.
- `StaticKeyAuth.Authenticate`: Skips the header if the key is empty.
- `AuthError`: Callers can branch on it with errors.As. Code carries the provider-specific machine code when the response body supplies one, and is empty when it has none. Message is the human-readable detail from the body, when present. Keys are hidden as in [StatusError].
- `AuthError.StatusCode`: Always 401 for the cases this type is constructed for.
- `CredentialInvalidator`: A provider calls Invalidate after the server rejects the credential as unusable (an HTTP 401), and the backing store discards it. Static API-key auth does not implement it, so a 401 there invalidates nothing.
- `CredentialInvalidator.Invalidate`: Implementations log their own failures; the caller treats the call as best-effort.
- `CredentialChecker`: It confirms the Auth will produce a credential now, for example by refreshing an expired OAuth token.
- `CodexAPI`: It speaks the Responses wire format, as [ResponsesAPI] does, with the ChatGPT backend's endpoint, model list and defaults.
- `NewCodexAPI`: effort sets the reasoning effort; an empty effort means the provider default.
- `CompactMessages`: The system message (messages[0]) and the last keepTurns turns stay intact; a turn is a user message and everything until the next. Older tool results over minBytes become stubs. The bool reports truncation; false returns the original slice.
- `Image.Data`: The bytes are shared, not copied, by every message and snapshot that holds the image. They must not be changed once given.
- `ModelLister`: Not all providers support this; callers should type-assert.
- `ModelLister.ListModels`: A rejected credential surfaces as an error.
- `AgentAPI.ListModels`: Returns an error if the endpoint is unavailable or auth fails. Implements ModelLister.
- `Message.Reasoning`: Nil for turns without one and for providers that do not produce reasoning. Some providers require the trace, with its signature, replayed verbatim on tool-use turns or the request fails.
- `Message.Images`: They are a user's or a tool result's. They are not in the JSON form; each provider encodes them its own way.
- `ReasoningTrace.Blocks`: The order must be preserved on replay.
- `ReasoningBlock.Type`: A "thinking" block has Text and Signature. A "redacted_thinking" block has opaque Data and no readable text.
- `ReasoningBlock.Signature`: It must be replayed verbatim.
- `ReasoningBlock.Data`: It is replayed verbatim.
- `Usage`: Populated from the provider's response when available. Counts are normalized across providers: PromptTokens is the fresh, uncached input and CachedTokens the cached input. The two are disjoint; total input per turn is PromptTokens plus CachedTokens.
- `Usage.PromptTokens`: Disjoint from CachedTokens.
- `Usage.CachedTokens`: Disjoint from PromptTokens. Zero when caching is not active.
- `Usage.CacheWriteTokens`: Disjoint from both PromptTokens and CachedTokens. Zero when no cache write occurred or the provider does not report it.
- `StreamEvent.Token`: Empty on the final event and on one that carries only Thinking.
- `StreamEvent.Thinking`: It holds what the provider shows and is not part of the answer.
- `StreamEvent.ToolCalls`: Populated when Done is true.
- `StreamEvent.Reasoning`: Populated when Done is true for providers that produce one, else nil.
- `StreamEvent.Usage`: Populated on the final event when the provider reports usage. Nil when unavailable.
- `StreamEvent.Truncated`: ToolCalls on a truncated event may have incomplete arguments and must not be executed.
- `StreamEvent.Err`: When non-nil this is the final event and Done is also set. Any accumulated content, tool calls or usage may be partial. Consumers must surface Err instead of treating the turn as complete. Nil on success.
- `CacheControl`: Supported by Anthropic models via OpenRouter.
- `OutputCapEscalator`: It is an optional capability. Every provider in this package implements it; foreign providers may not, so callers type-assert.
- `OutputCapEscalator.MaxTokens`: Zero means the field is omitted and the provider default applies.
- `OutputCapEscalator.SetMaxTokens`: Zero restores the provider default where the API allows it.
- `Provider`: Implementations should pass [github.com/latebit-io/nib/kit/contracttest.Provider]: the channel closes on completion and cancel, no events follow Done, Truncated implies Done, and concurrent Stream calls are safe.
- `Provider.Stream`: The channel is closed when the response is complete or ctx is cancelled.
- `Effort`: Providers map it to their own reasoning control. The empty value means unset: no reasoning field is sent and the provider's default applies. Effort is fixed at provider construction.
- `Effort.IsValid`: The empty value (unset) is valid. Providers apply their default for an unrecognized value.
- `NewModelRegistry`: The TTL controls how often the cache is refreshed from the network. A zero TTL means the cache never expires and is refreshed only manually.
- `ModelRegistry.Models`: It refreshes if the cache is stale or missing. Only models with tool_call support are returned.
- `ModelRegistry.Refresh`: Returns an error if the fetch fails; the existing cache is preserved on failure.
- `ResponsesAPI`: It speaks the Responses API wire format at the base URL's /responses. [CodexAPI] speaks the same format to the ChatGPT backend.
- `NewResponsesAPI`: baseURL is like "https://api.example.com/v1". effort sets the reasoning effort; "" keeps the provider default.
- `RetryPolicy`: Only MaxAttempts is required; the zero value of every other field is a usable default. To test a policy's waits, run the test in testing/synctest, where they cost no real time.
- `RetryPolicy.MaxAttempts`: Must be at least 1; a value of 1 means no retries.
- `RetryPolicy.BaseDelay`: Each further retry doubles it, up to MaxDelay. Zero or negative retries immediately.
- `RetryPolicy.MaxDelay`: When a provider asks for longer through Retry-After, the error is returned instead.
- `RetryPolicy.IsRetryable`: Nil means [IsTemporary]: timeouts, rate limits and provider-side failures.
- `RetryPolicy.OnRetry`: It gets the Stream call's ctx, the attempt that failed (1-based), the wait ahead and the error.
- `IsTemporary`: True for a temporary [StatusError] or [StreamError]. A transport failure is not one.
- `WithRetry`: It retries an error from Stream or one its first event carries; Stream returns at that event. Streamed thinking is an event: a failure after it is not retried. Panics on an invalid policy.
- `SchemaFor`: Fields are named as encoding/json names them. A field is required unless omitempty or omitzero; a required pointer may be null. Undescribable types fail.
- `DecodeArguments`: The checks are those of [FunctionParams.Validate].
- `FunctionParams.Validate`: It reports every violation, joined. Empty arguments count as {}, and null for an optional field counts as leaving it out.
- `StatusError`: A rejected credential is an [AuthError] instead. Branch on it with errors.As, not by matching the message. A credential of 8 or more characters that the request carried reads [key] in its texts, also JSON- or URL-escaped or cut short by a limit. Errors of a failed request or a refused redirect hide it too; what errors.Unwrap returns does not.
- `StatusError.Code`: Empty when the body carries none.
- `StatusError.RetryAfter`: Zero when it gave none.
- `StatusError.Error`: The text keeps the "status NNN" wording callers match on.
- `StatusError.Temporary`: True for a timeout, a rate limit or a failure on the provider's side.
- `StreamError`: It is the terminal [StreamEvent.Err]; what was streamed before it is partial. Keys are hidden as in [StatusError].
- `StreamError.Code`: Some relays send an HTTP status as text. Empty when the provider gave none.
- `StreamError.Detail`: It is bounded and on one line.
- `StreamError.Temporary`: It goes by the provider's code and its error type. A numeric Code is read as the HTTP status a relay passed on.
- `EstimateTokens`: It assumes about 4 characters per token, accurate within about 15% for English text and source code.
- `InputEstimate`: All values are client-side approximations.
- `EstimateMessageTokens`: messages[0] with role "system" counts as System, the serialized tools as Tools, the trailing block of new messages as New, and the messages in between as History.
- `FunctionParams`: It is sent as written to every provider: no keyword is stripped or adapted. An endpoint that lacks a keyword rejects the request.
- `FunctionParam`: Only Type and Description are always written; the rest are omitted when empty. Strict validators require Items whenever Type is "array".
- `FunctionParam.Items`: Required when Type is "array".
- `FunctionParam.Nullable`: Type is written as ["T","null"] and null joins a non-empty Enum.
- `FunctionParam.UnmarshalJSON`: A union of two non-null types is an error.

## ai/llmconfig

Configuration comes from global and project-level config files, with environment variable overrides.

- `Profile.APIKeyEnv`: It never stores the key itself.
- `Profile.PromptCaching`: Nil means inherit from the lower-priority layer during config merging.
- `Profile.OAuthProvider`: For example "openai" for ChatGPT or "copilot" for GitHub Copilot. When set, auth uses OAuth tokens instead of the APIKeyEnv static key.
- `Profile.API`: One of [APIChat], [APIMessages] or [APIResponses]. Empty picks one from the base URL and sign-in.
- `Profile.Effort`: Empty is the provider's default, which for some models is no reasoning at all.
- `Config`: Both global and project files share this format. Fields left unset are inherited from lower-priority sources during merge.
- `Resolved`: Produced by [Resolve]. The API key is kept private: use [Resolved.NewProvider] to create a provider, or [Resolved.HasProvider] to check availability.
- `Resolved.OAuthProvider`: For example "openai" or "copilot". Empty means static API key auth.
- `Resolved.Auth`: When set, NewProvider uses it instead of creating a StaticKeyAuth from the API key. The OAuth wiring layer sets it after a successful login.
- `Resolved.API`: Empty means picked by heuristic.
- `Resolved.Effort`: Empty means the provider default. Set it on a cloned Resolved to build a provider with a specific effort. OpenAI-style providers map it to reasoning_effort; the Anthropic provider maps it to an extended-thinking budget.
- `Resolved.DisplayModel`: Strips any provider prefix: "google/gemini-3.8-flash" becomes "gemini-3.8-flash".
- `Resolved.HasProvider`: It needs credentials (an API key, else OAuth) and a configuration [Resolved.Validate] accepts.
- `Resolved.Validate`: Missing credentials are not reported. It reports an api or effort nib does not know, or a ChatGPT sign-in pointed away from its backend.
- `Resolved.SetAPIKey`: No-op for OAuth profiles.
- `Resolved.WithoutCredentials`: The copy has no API key and no Auth; r is unchanged.
- `Resolved.NewProvider`: Profiles with both OAuthProvider and APIKeyEnv prefer the API key when available, falling back to OAuth. OAuth-only profiles require Auth. Returns nil if insufficient configuration exists.
- `Config.ProfileNames`: Returns nil if no profiles are defined.
- `Resolve`: Each layer goes over the one before: defaults, ~/.nib/llm.json ([brand.ConfigDir]), the project's .project/llm.json (skipped when projectRoot is ""), then LLM_* variables. An untrusted project file loses its `base_url`, `api_key_env`, `oauth_provider` and `api` where they differ from the layers below, its own profiles, and an `active` naming one of them; see [TrustProject].
- `ErrUntrusted`: Wrapped by [Config.Untrusted]'s error.
- `Config.Untrusted`: Nil unless [Resolve] left out an untrusted project file's settings; the error names those profiles, sorted, and wraps [ErrUntrusted].
- `Config.Dropped`: Reports a profile only the untrusted project file defines, which [Resolve] left out.
- `Config.Diverted`: Nil unless the untrusted project file reroutes profile, or named as active a profile only it defines (then every start is held). The error wraps [Config.Untrusted]'s.
- `Route`: Two profiles with equal routes send the same credentials to the same place.
- `Profile.Route`: The address has trailing slashes trimmed, and [DefaultBaseURL] stands in for an empty one.
- `TrustProject`: Reads .project/llm.json once, through projectRoot's real path (links resolved), and passes it to approve; only when approve returns nil does it record the SHA-256 of those same bytes in llm-trust.json beside [GlobalConfigPath], keyed by projectRoot's absolute path with links resolved, and returns the file as approved. Any later byte change, or the same bytes in another folder, is untrusted. Writes take turns through llm-trust.json.lock where the system has flock. Refused when the file is absent or not valid JSON.
- `ResolveProfile`: Returns nil if the profile doesn't exist. Use [Resolved.HasProvider] to check whether the returned config has an API key.
- `ResolveNamed`: Returns nil if the profile doesn't exist. Unlike `ResolveProfile`, `LLM_API_KEY` is the key only for a profile that names no key variable, or when `LLM_BASE_URL` is set; a profile naming its own variable reads that variable. `LLM_BASE_URL` and `LLM_MODEL` apply, except to a sign-in profile; `LLM_EFFORT` always applies. No fallback to another profile.
- `EnvProfile`: The `Profile` of a configuration [Resolve] built with no profile chosen. A profile a file names `env` shares the label.
- `SaveSelection`: It keeps the existing file's other settings and writes atomically. If modelID is empty, only the active profile is saved; if non-empty, the profile's model is overridden in the global config. The profile is the one with exactly that name; a profile whose name differs in letter case is another profile. A link is followed to the file it names. An empty file counts as no settings. Other profiles are written back as they were; key order and spacing are not kept. The file is left as it is, with an error saying why, when it is not valid JSON, does not decode as a Config, gives a top-level key twice or names one profile twice, gives a field of the saved profile twice while a model is being saved, is not a regular file, is read-only, or is a link that cannot be followed. Letter case does not count for a repeated key or field, as for the decoder. Saves take turns through an advisory lock on the file plus .lock (beside the file a link names) where the system has flock. Writers that skip the lock, such as a hand edit, are not detected.
- `GlobalConfigPath`: The directory is [brand.ConfigDir], ~/.nib. Returns "" when that cannot be resolved.
- `WireOAuth`: It attaches only when the profile's provider has a usable token in store, and reports whether it did.
- `Resolved.CheckAuth`: It refreshes an expired OAuth token. Returns nil when no authenticator is wired or it cannot check itself.
- `WireStoredKey`: It reports whether it did. A profile that already has credentials is left alone, as are OAuth profiles; a key from the environment keeps priority. It finds a key under the bare profile name. nib itself saves keys under the name and the profile's own address and does not call it; see kit/nib SaveKey.
- `WireDefaultKeyStore`: It returns the store, or the error that kept it from being opened. Like [WireStoredKey], it looks up the bare profile name.

## ai/llmtest

They are for tests of code that drives a provider.

- `Scripted`: Streams are served in order. A call past the last one gets a stream that closes at once.
- `FailingFirst`: The first n Stream calls fail with err; every later call goes to then.
- `Blocking`: The stream closes, without a Done event, when ctx ends.

## ai/oauth

It serves providers with subscription-based access (ChatGPT, GitHub Copilot). It supports two flows: device code (RFC 8628 plus an OpenAI variant) for terminal environments, and Authorization Code + PKCE for browser-based environments. Tokens are stored on disk and refreshed automatically.

- `CopilotTokenSource`: It stores the long-lived GitHub OAuth token and exchanges it for short-lived Copilot session tokens as needed.
- `CopilotTokenSource.Token`: It exchanges the stored GitHub token for a new session token if the current one is expired.
- `RequestCopilotDeviceCode`: It returns the device code for display to the user. Call CompleteCopilotDeviceFlow to poll for authorization and store the token.
- `KeyStore`: It is safe for concurrent use. The names are whatever the caller stores under; nib stores the URL query-escaped profile name, @, and the profile's own address. Put and Delete reload the file under an advisory lock (the path plus .lock, where the system has flock), so stores in several processes keep one another's keys. A file holding null is a store with no keys.
- `NewKeyStore`: If the file exists, its contents are loaded. Missing files are not an error.
- `DefaultKeyStorePath`: The directory is [brand.ConfigDir], ~/.nib. Returns an error when that cannot be resolved.
- `KeyStore.Put`: It reloads the file under the lock first, so after a failed write the cache holds the file as it was read. Returns an error if the key is empty or whitespace-only.
- `KeyStore.Delete`: Like Put, it reloads under the lock, which it takes even when the key is absent.
- `KeyStore.HasKey`: Whitespace is trimmed, consistent with Put's validation.
- `Login`: It uses the provider's flow: the browser for OpenAI, a device code for Copilot.
- `Token.Valid`: A token within 30 seconds of expiry counts as expired.
- `Token.Usable`: True when it is valid now or carries a refresh token a [TokenSource] can exchange after expiry. Nil-safe.
- `Authenticator.Authenticate`: For OpenAI it also sets ChatGPT-Account-Id.
- `Authenticator.Ready`: It refreshes the token if needed.
- `Authenticator.Invalidate`: Best-effort: a store-delete failure is logged, not returned. No-op when the source cannot invalidate, which stays usable; callers can invoke it unconditionally after an auth failure.
- `FlowCallbacks.OnBrowserOpen`: When set, a browser that fails to open does not end the flow.
- `FlowCallbacks.OnDeviceCode`: The person enters it at its VerificationURI. A device code flow cannot run without it.
- `OpenAITokenSource`: It refreshes expired tokens automatically.
- `OpenAITokenSource.Invalidate`: Called after the Codex endpoint rejects the token with a 401. Removing it makes [Store.HasToken] report false.
- `Store`: It is safe for concurrent use.
- `NewStore`: If the file exists, its contents are loaded. Missing files are not an error.
- `DefaultStorePath`: The directory is [brand.ConfigDir], ~/.nib. Returns an error when that cannot be resolved.
- `Store.DeleteIf`: match receives a copy of the current on-disk token. A token another goroutine or process just stored is never removed by mistake.
- `Store.Reload`: Tokens another process wrote become visible to Get. On error the cached tokens are kept.

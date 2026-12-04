package mcp

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/monsterxx03/tachi/config"
	"github.com/monsterxx03/tachi/pkg/fileutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newUserScopeEnv creates a userScopedTokenStore for storage key "server-key"
// backed by a temp base dir, mirroring the isolation used by token_store_test.
func newUserScopeEnv(t *testing.T) (*userScopedTokenStore, string) {
	t.Helper()
	return newUserScopeEnvForKey(t, "server-key")
}

// newUserScopeEnvForKey is newUserScopeEnv with an explicit storage key.
func newUserScopeEnvForKey(t *testing.T, storageKey string) (*userScopedTokenStore, string) {
	t.Helper()
	baseDir := t.TempDir()
	config.SetBaseDir(baseDir)
	t.Cleanup(func() { config.SetBaseDir("") })

	store, err := newUserScopedTokenStore(storageKey, nil)
	require.NoError(t, err)
	return store, filepath.Join(baseDir, "mcp_tokens")
}

// writeUserTokenFile writes a per-user token file exactly as a channel would
// (matching transport.Token's JSON layout).
func writeUserTokenFile(t *testing.T, tokensDir, userKey, accessToken string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(tokensDir, 0o700))
	tok := &transport.Token{AccessToken: accessToken, TokenType: "Bearer", ExpiresIn: 3600}
	require.NoError(t, fileutil.AtomicWriteJSONPrivate(filepath.Join(tokensDir, userKey+".json"), tok))
}

func TestUserScopedTokenStore_PrefersUserToken(t *testing.T) {
	store, tokensDir := newUserScopeEnv(t)

	// Server-level token (the legacy default).
	require.NoError(t, store.SaveToken(t.Context(), &transport.Token{AccessToken: "server-token", TokenType: "Bearer"}))
	// Per-user token, as refreshed by the channel when the message landed.
	writeUserTokenFile(t, tokensDir, "san.zhang", "user-token")

	ctx := WithMCPTokenUser(t.Context(), "san.zhang")
	got, err := store.GetToken(ctx)
	require.NoError(t, err)
	assert.Equal(t, "user-token", got.AccessToken)
}

func TestUserScopedTokenStore_FallsBackWhenUserFileMissing(t *testing.T) {
	store, _ := newUserScopeEnv(t)

	require.NoError(t, store.SaveToken(t.Context(), &transport.Token{AccessToken: "server-token", TokenType: "Bearer"}))

	// ctx carries a user key but no per-user file exists (e.g. the channel
	// could not refresh it) → server-level token is used.
	ctx := WithMCPTokenUser(t.Context(), "san.zhang")
	got, err := store.GetToken(ctx)
	require.NoError(t, err)
	assert.Equal(t, "server-token", got.AccessToken)
}

func TestUserScopedTokenStore_FallsBackOnCorruptUserFile(t *testing.T) {
	store, tokensDir := newUserScopeEnv(t)

	require.NoError(t, store.SaveToken(t.Context(), &transport.Token{AccessToken: "server-token", TokenType: "Bearer"}))
	require.NoError(t, os.MkdirAll(tokensDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tokensDir, "san.zhang.json"), []byte("{not json"), 0o600))

	ctx := WithMCPTokenUser(t.Context(), "san.zhang")
	got, err := store.GetToken(ctx)
	require.NoError(t, err)
	assert.Equal(t, "server-token", got.AccessToken)
}

func TestUserScopedTokenStore_NoUserKeyUsesServerToken(t *testing.T) {
	store, _ := newUserScopeEnv(t)

	require.NoError(t, store.SaveToken(t.Context(), &transport.Token{AccessToken: "server-token", TokenType: "Bearer"}))

	// Non-MCPTokenUserChannel turns never tag the ctx — legacy behaviour.
	got, err := store.GetToken(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "server-token", got.AccessToken)
}

func TestUserScopedTokenStore_NoTokenAnywhere(t *testing.T) {
	store, _ := newUserScopeEnv(t)

	_, err := store.GetToken(WithMCPTokenUser(t.Context(), "san.zhang"))
	assert.ErrorIs(t, err, transport.ErrNoToken)
}

func TestMCPTokenUserCtxHelpers(t *testing.T) {
	ctx := context.Background()
	assert.Equal(t, "", MCPTokenUserFromCtx(ctx))

	ctx = WithMCPTokenUser(ctx, "san.zhang")
	assert.Equal(t, "san.zhang", MCPTokenUserFromCtx(ctx))

	var nilCtx context.Context // typed-nil interface exercises the nil-context guard
	assert.Equal(t, "", MCPTokenUserFromCtx(nilCtx))
}

func TestUserScopedTokenStore_LocalhostSkipsUserScope(t *testing.T) {
	// Local dev servers (storage key contains "localhost") must always use
	// the server-level token, even when the ctx carries a participant key
	// and a matching per-user token file exists.
	store, tokensDir := newUserScopeEnvForKey(t, "localhost_dev_server")

	require.NoError(t, store.SaveToken(t.Context(), &transport.Token{AccessToken: "server-token", TokenType: "Bearer"}))
	writeUserTokenFile(t, tokensDir, "san.zhang", "user-token")

	ctx := WithMCPTokenUser(t.Context(), "san.zhang")
	got, err := store.GetToken(ctx)
	require.NoError(t, err)
	assert.Equal(t, "server-token", got.AccessToken)
}

// newUserScopeEnvWithServerUsers is newUserScopeEnvForKey with an explicit
// server_token_users list.
func newUserScopeEnvWithServerUsers(t *testing.T, users []string) (*userScopedTokenStore, string) {
	t.Helper()
	baseDir := t.TempDir()
	config.SetBaseDir(baseDir)
	t.Cleanup(func() { config.SetBaseDir("") })

	store, err := newUserScopedTokenStore("server-key", users)
	require.NoError(t, err)
	return store, filepath.Join(baseDir, "mcp_tokens")
}

// A participant listed in server_token_users acts through the server-level
// token even though their own per-user token exists.
func TestUserScopedTokenStore_ServerTokenUsers(t *testing.T) {
	store, tokensDir := newUserScopeEnvWithServerUsers(t, []string{"product.one"})
	require.NoError(t, store.SaveToken(t.Context(), &transport.Token{AccessToken: "server-token", TokenType: "Bearer"}))
	writeUserTokenFile(t, tokensDir, "product.one", "product-token")
	writeUserTokenFile(t, tokensDir, "dev.one", "dev-token")

	got, err := store.GetToken(WithMCPTokenUser(t.Context(), "product.one"))
	require.NoError(t, err)
	assert.Equal(t, "server-token", got.AccessToken)

	// Everyone else keeps their own token.
	got, err = store.GetToken(WithMCPTokenUser(t.Context(), "dev.one"))
	require.NoError(t, err)
	assert.Equal(t, "dev-token", got.AccessToken)
}

func TestUserScopedTokenStore_ServerTokenUsersCaseInsensitive(t *testing.T) {
	store, tokensDir := newUserScopeEnvWithServerUsers(t, []string{" Product.One "})
	require.NoError(t, store.SaveToken(t.Context(), &transport.Token{AccessToken: "server-token", TokenType: "Bearer"}))
	writeUserTokenFile(t, tokensDir, "product.one", "product-token")

	got, err := store.GetToken(WithMCPTokenUser(t.Context(), "product.one"))
	require.NoError(t, err)
	assert.Equal(t, "server-token", got.AccessToken)
}

// Without a participant context there is nothing to override: the server token
// is the only choice, list or no list.
func TestUserScopedTokenStore_ServerTokenUsersWithoutUserCtx(t *testing.T) {
	store, _ := newUserScopeEnvWithServerUsers(t, []string{"product.one"})
	require.NoError(t, store.SaveToken(t.Context(), &transport.Token{AccessToken: "server-token", TokenType: "Bearer"}))

	got, err := store.GetToken(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "server-token", got.AccessToken)
}

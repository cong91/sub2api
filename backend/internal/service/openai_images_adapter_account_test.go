//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestImageEditAdapterAccountExtraUpdateRoundTrip(t *testing.T) {
	repo := &updateAccountCredsRepoStub{account: &Account{
		ID: 3737, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive,
		Credentials: map[string]any{"api_key": "synthetic-test"},
		Extra:       map[string]any{"custom_setting": "preserved"},
	}}
	svc := &adminServiceImpl{accountRepo: repo}
	updated, err := svc.UpdateAccount(context.Background(), 3737, &UpdateAccountInput{Extra: map[string]any{
		"custom_setting": "preserved", "openai_image_edit_format": "url_array",
	}})
	require.NoError(t, err)
	require.Equal(t, "url_array", updated.Extra["openai_image_edit_format"])
	require.Equal(t, "preserved", updated.Extra["custom_setting"])
	reread, err := repo.GetByID(context.Background(), 3737)
	require.NoError(t, err)
	require.Equal(t, "url_array", reread.Extra["openai_image_edit_format"])
	_, err = svc.UpdateAccount(context.Background(), 3737, &UpdateAccountInput{Name: "renamed"})
	require.NoError(t, err)
	require.Equal(t, "url_array", repo.account.Extra["openai_image_edit_format"])
	_, err = svc.UpdateAccount(context.Background(), 3737, &UpdateAccountInput{Extra: map[string]any{
		"custom_setting": "preserved", "openai_image_edit_format": "passthrough",
	}})
	require.NoError(t, err)
	require.Equal(t, "passthrough", repo.account.Extra["openai_image_edit_format"])
	require.Equal(t, "preserved", repo.account.Extra["custom_setting"])
}

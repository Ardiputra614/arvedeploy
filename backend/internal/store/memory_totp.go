package store

import (
	"context"
	"strings"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

func (m *MemoryStore) GetUserByGitHubLogin(_ context.Context, login string) (*models.User, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, u := range m.users {
		if login != "" && u.GitHubID != 0 && strings.EqualFold(u.GitHubLogin, login) {
			cp := u
			return &cp, nil
		}
	}
	return nil, ErrNotFound
}

func (m *MemoryStore) SetUserTOTP(_ context.Context, userID string, secret []byte, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[userID]
	if !ok {
		return ErrNotFound
	}
	u.TOTPSecret, u.TOTPEnabled = append([]byte(nil), secret...), enabled
	m.users[userID] = u
	return nil
}

func (m *MemoryStore) UseTOTPStep(_ context.Context, userID string, step int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if step <= m.totpSteps[userID] {
		return false, nil
	}
	m.totpSteps[userID] = step
	return true, nil
}

package auth

import "time"

const refreshSettles = 2 * time.Minute

func (c *Credential) RefreshInterrupted(now time.Time) bool {
	return c.RetiredAt.IsZero() && !c.RefreshInDoubtSince.IsZero() && now.Sub(c.RefreshInDoubtSince) > refreshSettles && now.After(c.ExpiresAt)
}

func RefreshInterrupted(dir, profile string, now time.Time) bool {
	c, err := LoadIdentity(dir, profile)
	return err == nil && c.RefreshInterrupted(now)
}

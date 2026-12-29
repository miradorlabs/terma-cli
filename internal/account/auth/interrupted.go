package auth

import "time"

const refreshSettles = 10 * time.Minute

func (c *Credential) RefreshInterrupted(now time.Time) bool {
	return c.RetiredAt.IsZero() && !c.RefreshInDoubtSince.IsZero() && now.Sub(c.RefreshInDoubtSince) > refreshSettles && now.Sub(c.ExpiresAt) > refreshSettles
}

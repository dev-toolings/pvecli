package pve

import "context"

// TFAUser est un compte et ses seconds facteurs.
type TFAUser struct {
	UserID  string `json:"userid"`
	Entries []struct {
		Type   string   `json:"type"`
		Enable *flexInt `json:"enable"`
	} `json:"entries"`
}

// HasFactor dit si le compte a un second facteur actif. Les codes de secours
// seuls n'en sont pas un : ils remplacent un facteur perdu.
func (u TFAUser) HasFactor() bool {
	for _, e := range u.Entries {
		if e.Type != "recovery" && (e.Enable == nil || *e.Enable != 0) {
			return true
		}
	}
	return false
}

// TFA liste les seconds facteurs des comptes visibles par le jeton.
//
// GET /access/tfa
func (c *Client) TFA(ctx context.Context) ([]TFAUser, error) {
	var out []TFAUser
	if err := c.get(ctx, epTFA, nil, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// UncoveredGuest est un guest qu'aucun job de sauvegarde ne couvre.
type UncoveredGuest struct {
	VMID int       `json:"vmid"`
	Name string    `json:"name"`
	Type GuestType `json:"type"`
}

// NotBackedUp liste les guests absents de tout job de sauvegarde.
//
// GET /cluster/backup-info/not-backed-up
func (c *Client) NotBackedUp(ctx context.Context) ([]UncoveredGuest, error) {
	var out []UncoveredGuest
	if err := c.get(ctx, epNotBackedUp, nil, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

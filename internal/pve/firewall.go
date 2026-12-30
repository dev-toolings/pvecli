package pve

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// FwOptions est le sous-ensemble des options de firewall d'un guest qui nous
// intéresse : est-il actif, et quelle est sa politique par défaut en entrée.
type FwOptions struct {
	Enable    int    `json:"enable"`
	PolicyIn  string `json:"policy_in"`
	PolicyOut string `json:"policy_out"`
}

// FwRule est une règle de firewall, telle que PVE la rend et l'accepte.
type FwRule struct {
	Pos     int    `json:"pos"`
	Type    string `json:"type"`
	Action  string `json:"action"`
	Enable  int    `json:"enable"`
	Proto   string `json:"proto"`
	Dport   string `json:"dport"`
	Source  string `json:"source"`
	Dest    string `json:"dest"`
	Comment string `json:"comment"`

	// Ce qui restreint encore la règle. Les taire ferait passer « SSH depuis
	// telle IP » pour « tout accepter depuis telle IP ».
	Macro    string `json:"macro,omitempty"`
	Iface    string `json:"iface,omitempty"`
	Sport    string `json:"sport,omitempty"`
	ICMPType string `json:"icmp-type,omitempty"`

	// Digest est l'empreinte du fichier de règles entier, pas de la règle.
	Digest string `json:"digest,omitempty"`
}

// IPSet est un ensemble d'IP réutilisable, déclaré au niveau datacenter.
type IPSet struct {
	Name    string `json:"name"`
	Comment string `json:"comment"`
}

// IPSetEntry est une entrée d'un IPSet — une IP ou un CIDR.
type IPSetEntry struct {
	CIDR    string `json:"cidr"`
	Comment string `json:"comment"`
	Nomatch int    `json:"nomatch"`
}

// ClusterFirewallEnabled dit si le firewall datacenter est actif. C'est la
// bascule maîtresse : tant qu'elle est à 0, AUCUNE règle de guest ne filtre,
// et « lxc firewall enable » ne protège rien. On la lit pour pouvoir avertir.
func (c *Client) ClusterFirewallEnabled(ctx context.Context) (bool, error) {
	var o struct {
		Enable int `json:"enable"`
	}
	if err := c.get(ctx, epClusterFwOptions, nil, nil, &o); err != nil {
		return false, err
	}
	return o.Enable != 0, nil
}

// ClusterFwOptions lit les options du firewall datacenter.
func (c *Client) ClusterFwOptions(ctx context.Context) (*FwOptions, error) {
	var o FwOptions
	if err := c.get(ctx, epClusterFwOptions, nil, nil, &o); err != nil {
		return nil, err
	}
	return &o, nil
}

// NodeFirewallEnabled dit si l'hôte applique le firewall. L'absence de la clé
// vaut 1 : c'est le défaut du schéma.
func (c *Client) NodeFirewallEnabled(ctx context.Context, node string) (bool, error) {
	var o struct {
		Enable *flexInt `json:"enable"`
	}
	if err := c.get(ctx, epNodeFwOptions, []string{node}, nil, &o); err != nil {
		return false, err
	}
	return o.Enable == nil || *o.Enable != 0, nil
}

// byKind choisit l'endpoint du type de guest : les deux familles ont les mêmes
// routes de firewall, sous un préfixe différent.
func byKind(kind GuestType, lxc, qemu endpoint) endpoint {
	if kind == TypeLXC {
		return lxc
	}
	return qemu
}

// GuestFwOptions lit les options de firewall du guest.
func (c *Client) GuestFwOptions(ctx context.Context, node string, kind GuestType, vmid int) (*FwOptions, error) {
	var o FwOptions
	if err := c.get(ctx, byKind(kind, epLXCFwOptions, epQemuFwOptions), []string{node, strconv.Itoa(vmid)}, nil, &o); err != nil {
		return nil, err
	}
	return &o, nil
}

// SetGuestFwOptions écrit les options passées (enable, policy_in, …).
func (c *Client) SetGuestFwOptions(ctx context.Context, node string, kind GuestType, vmid int, v url.Values) error {
	return c.post(ctx, byKind(kind, epLXCFwOptionsSet, epQemuFwOptionsSet), []string{node, strconv.Itoa(vmid)}, v, nil)
}

// GuestFwRules liste les règles du guest, dans l'ordre où elles s'appliquent.
func (c *Client) GuestFwRules(ctx context.Context, node string, kind GuestType, vmid int) ([]FwRule, error) {
	var r []FwRule
	if err := c.get(ctx, byKind(kind, epLXCFwRules, epQemuFwRules), []string{node, strconv.Itoa(vmid)}, nil, &r); err != nil {
		return nil, err
	}
	return r, nil
}

// AddGuestFwRule ajoute une règle. Les champs vont dans v (type, action, proto…).
func (c *Client) AddGuestFwRule(ctx context.Context, node string, kind GuestType, vmid int, v url.Values) error {
	return c.post(ctx, byKind(kind, epLXCFwRuleCreate, epQemuFwRuleCreate), []string{node, strconv.Itoa(vmid)}, v, nil)
}

// DeleteGuestFwRule retire la règle à la position pos. Avec digest, PVE refuse
// si les règles ont changé depuis leur lecture.
func (c *Client) DeleteGuestFwRule(ctx context.Context, node string, kind GuestType, vmid, pos int, digest string) error {
	v := url.Values{}
	if digest != "" {
		v.Set("digest", digest)
	}
	return c.del(ctx, byKind(kind, epLXCFwRuleDelete, epQemuFwRuleDelete), []string{node, strconv.Itoa(vmid), strconv.Itoa(pos)}, v, nil)
}

// NodeFwRules liste les règles du firewall de l'hôte, dans leur ordre d'application.
func (c *Client) NodeFwRules(ctx context.Context, node string) ([]FwRule, error) {
	var r []FwRule
	if err := c.get(ctx, epNodeFwRules, []string{node}, nil, &r); err != nil {
		return nil, err
	}
	return r, nil
}

// AddNodeFwRule ajoute une règle au firewall de l'hôte (type, action, proto…).
func (c *Client) AddNodeFwRule(ctx context.Context, node string, v url.Values) error {
	return c.post(ctx, epNodeFwRuleCreate, []string{node}, v, nil)
}

// DeleteNodeFwRule retire la règle de l'hôte à la position pos. Une position
// n'identifie rien : tout ajout décale les suivantes. Avec digest, PVE refuse si
// les règles ont changé depuis leur lecture.
func (c *Client) DeleteNodeFwRule(ctx context.Context, node string, pos int, digest string) error {
	v := url.Values{}
	if digest != "" {
		v.Set("digest", digest)
	}
	return c.del(ctx, epNodeFwRuleDelete, []string{node, strconv.Itoa(pos)}, v, nil)
}

// NICFirewallChange calcule les interfaces à réécrire pour poser (ou retirer)
// « firewall=1 ». Sans ce drapeau sur l'interface, les règles du guest ne
// s'appliquent tout simplement pas : c'est le point qu'on oublie et qui fait
// croire à un firewall inopérant.
//
// Un conteneur n'est traité que sur net0. Une VM l'est sur toutes ses
// interfaces : une seule oubliée suffirait à contourner le filtrage.
func NICFirewallChange(kind GuestType, cfg GuestConfig, on bool) (url.Values, error) {
	if cfg.String("net0") == "" && (kind == TypeLXC || len(guestNICs(cfg)) == 0) {
		return nil, fmt.Errorf("le guest n'a pas d'interface net0")
	}
	v := url.Values{}
	for _, key := range guestNICs(cfg) {
		if kind == TypeLXC && key != "net0" {
			continue
		}
		if nic := cfg.String(key); withFirewallFlag(nic, on) != nic {
			v.Set(key, withFirewallFlag(nic, on))
		}
	}
	return v, nil
}

// UnfilteredNICs nomme les interfaces d'un guest sans « firewall=1 ».
func UnfilteredNICs(cfg GuestConfig) []string {
	var out []string
	for _, key := range guestNICs(cfg) {
		if nic := cfg.String(key); withFirewallFlag(nic, true) != nic {
			out = append(out, key)
		}
	}
	return out
}

// guestNICs rend les clés netN d'une configuration, triées.
func guestNICs(cfg GuestConfig) []string {
	var out []string
	for key := range cfg {
		if n, ok := strings.CutPrefix(key, "net"); ok {
			if _, err := strconv.Atoi(n); err == nil {
				out = append(out, key)
			}
		}
	}
	sort.Strings(out)
	return out
}

// withFirewallFlag renvoie l'option net0 avec firewall=0/1, en remplaçant le
// drapeau s'il existe déjà et en le préservant sinon — sans toucher au reste
// (bridge, ip, gw…).
func withFirewallFlag(net string, on bool) string {
	want := "firewall=1"
	if !on {
		want = "firewall=0"
	}
	parts := strings.Split(net, ",")
	for i, p := range parts {
		if strings.HasPrefix(p, "firewall=") {
			parts[i] = want
			return strings.Join(parts, ",")
		}
	}
	return strings.Join(append(parts, want), ",")
}

// IPSets liste les ensembles d'IP du datacenter.
func (c *Client) IPSets(ctx context.Context) ([]IPSet, error) {
	var s []IPSet
	if err := c.get(ctx, epClusterIPSets, nil, nil, &s); err != nil {
		return nil, err
	}
	return s, nil
}

// CreateIPSet crée un ensemble d'IP (idempotent côté appelant : PVE refuse un
// doublon, à l'appelant de l'ignorer s'il le souhaite).
func (c *Client) CreateIPSet(ctx context.Context, name, comment string) error {
	v := url.Values{}
	v.Set("name", name)
	if comment != "" {
		v.Set("comment", comment)
	}
	return c.post(ctx, epClusterIPSetNew, nil, v, nil)
}

// IPSetEntries liste les entrées d'un ensemble.
func (c *Client) IPSetEntries(ctx context.Context, name string) ([]IPSetEntry, error) {
	var e []IPSetEntry
	if err := c.get(ctx, epClusterIPSet, []string{name}, nil, &e); err != nil {
		return nil, err
	}
	return e, nil
}

// AddIPSetEntry ajoute une IP ou un CIDR à l'ensemble.
func (c *Client) AddIPSetEntry(ctx context.Context, name, cidr, comment string) error {
	v := url.Values{}
	v.Set("cidr", cidr)
	if comment != "" {
		v.Set("comment", comment)
	}
	return c.post(ctx, epClusterIPSetAdd, []string{name}, v, nil)
}

// DelIPSetEntry retire une entrée de l'ensemble.
func (c *Client) DelIPSetEntry(ctx context.Context, name, cidr string) error {
	return c.del(ctx, epClusterIPSetDel, []string{name, cidr}, nil, nil)
}

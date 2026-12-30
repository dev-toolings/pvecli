package pve

import "strings"

// endpoint is one API path this client knows how to call, in the
// {placeholder} form that docs/API-MAP.md uses.
//
// Paths are never written inline at the call site. That is not style: it is
// what makes the rule of PRD §6.3 — "no endpoint written from memory" —
// checkable by a test instead of by good intentions. TestNoInlineEndpoint
// fails on any string literal handed to Get/Post, and TestAPIMapCoverage fails
// on any endpoint below that API-MAP.md does not document.
type endpoint struct {
	Method  string
	Pattern string
}

// greedyPlaceholder names the placeholders that swallow the rest of the path,
// slashes included.
//
// {volume} is the only one: a volid is written "local:iso/debian.iso" and PVE
// splits it itself, so the slash must reach the node as a slash. Escaping it
// to %2F earns « unable to parse directory volume name 'iso%2Fdebian.iso' » —
// a 500 that blames the name rather than the encoding, which is exactly why
// it took a real round trip against the lab to find (PVX-051).
//
// The rule lives with the placeholder rather than with the endpoint because
// that is where it is true: any endpoint taking a {volume} needs it.
var greedyPlaceholder = map[string]bool{"{volume}": true, "{cidr}": true}

var (
	epVersion     = endpoint{"GET", "/version"}
	epNodes       = endpoint{"GET", "/nodes"}
	epNodeStatus  = endpoint{"GET", "/nodes/{node}/status"}
	epNodePower   = endpoint{"POST", "/nodes/{node}/status"}
	epClusterStat = endpoint{"GET", "/cluster/status"}
	epNextID      = endpoint{"GET", "/cluster/nextid"}
	epPermissions = endpoint{"GET", "/access/permissions"}
	epClusterRes  = endpoint{"GET", "/cluster/resources"}

	epUsers      = endpoint{"GET", "/access/users"}
	epUserCreate = endpoint{"POST", "/access/users"}
	epUser       = endpoint{"GET", "/access/users/{userid}"}
	epRoles      = endpoint{"GET", "/access/roles"}
	epRole       = endpoint{"GET", "/access/roles/{roleid}"}
	// Les trois écritures de rôle. Elles exigent « Sys.Modify » sur
	// « /access » — pas sur « / », ce que le permissions.check du schéma dit
	// explicitement. C'est ce qui rend un rôle sur mesure atteignable sans
	// donner Administrator : voir internal/pve/access.go et PVX-077.
	epRoleCreate  = endpoint{"POST", "/access/roles"}
	epRoleUpdate  = endpoint{"PUT", "/access/roles/{roleid}"}
	epRoleDelete  = endpoint{"DELETE", "/access/roles/{roleid}"}
	epACL         = endpoint{"GET", "/access/acl"}
	epACLUpdate   = endpoint{"PUT", "/access/acl"}
	epTokens      = endpoint{"GET", "/access/users/{userid}/token"}
	epTokenCreate = endpoint{"POST", "/access/users/{userid}/token/{tokenid}"}
	epTokenDelete = endpoint{"DELETE", "/access/users/{userid}/token/{tokenid}"}
	epToken       = endpoint{"GET", "/access/users/{userid}/token/{tokenid}"}

	epPools      = endpoint{"GET", "/pools"}
	epPoolCreate = endpoint{"POST", "/pools"}
	epPoolUpdate = endpoint{"PUT", "/pools"}
	epPoolDelete = endpoint{"DELETE", "/pools"}

	epQemuList     = endpoint{"GET", "/nodes/{node}/qemu"}
	epQemuCreate   = endpoint{"POST", "/nodes/{node}/qemu"}
	epQemuDelete   = endpoint{"DELETE", "/nodes/{node}/qemu/{vmid}"}
	epQemuUpdate   = endpoint{"PUT", "/nodes/{node}/qemu/{vmid}/config"}
	epQemuClone    = endpoint{"POST", "/nodes/{node}/qemu/{vmid}/clone"}
	epQemuTemplate = endpoint{"POST", "/nodes/{node}/qemu/{vmid}/template"}
	epQemuResize   = endpoint{"PUT", "/nodes/{node}/qemu/{vmid}/resize"}

	epQemuMigratePre = endpoint{"GET", "/nodes/{node}/qemu/{vmid}/migrate"}
	epQemuMigrate    = endpoint{"POST", "/nodes/{node}/qemu/{vmid}/migrate"}
	epLXCMigratePre  = endpoint{"GET", "/nodes/{node}/lxc/{vmid}/migrate"}
	epLXCMigrate     = endpoint{"POST", "/nodes/{node}/lxc/{vmid}/migrate"}

	epQemuSnapshots    = endpoint{"GET", "/nodes/{node}/qemu/{vmid}/snapshot"}
	epQemuSnapCreate   = endpoint{"POST", "/nodes/{node}/qemu/{vmid}/snapshot"}
	epQemuSnapRollback = endpoint{"POST", "/nodes/{node}/qemu/{vmid}/snapshot/{name}/rollback"}
	epQemuSnapDelete   = endpoint{"DELETE", "/nodes/{node}/qemu/{vmid}/snapshot/{name}"}
	epQemuAgentIfaces  = endpoint{"GET", "/nodes/{node}/qemu/{vmid}/agent/network-get-interfaces"}
	epQemuAgentExec    = endpoint{"POST", "/nodes/{node}/qemu/{vmid}/agent/exec"}
	epQemuAgentStatus  = endpoint{"GET", "/nodes/{node}/qemu/{vmid}/agent/exec-status"}
	// file-read is a GET with the path in the query string, not the POST that
	// its sibling agent/exec is. Sending it as POST earns a 501 naming the
	// method, which reads like a missing feature and is a wrong verb.
	epQemuAgentFileRead = endpoint{"GET", "/nodes/{node}/qemu/{vmid}/agent/file-read"}

	epLXCSnapshots    = endpoint{"GET", "/nodes/{node}/lxc/{vmid}/snapshot"}
	epLXCSnapCreate   = endpoint{"POST", "/nodes/{node}/lxc/{vmid}/snapshot"}
	epLXCSnapRollback = endpoint{"POST", "/nodes/{node}/lxc/{vmid}/snapshot/{name}/rollback"}
	epLXCSnapDelete   = endpoint{"DELETE", "/nodes/{node}/lxc/{vmid}/snapshot/{name}"}
	epQemuConfig      = endpoint{"GET", "/nodes/{node}/qemu/{vmid}/config"}
	epQemuStatus      = endpoint{"GET", "/nodes/{node}/qemu/{vmid}/status/current"}
	epQemuAction      = endpoint{"POST", "/nodes/{node}/qemu/{vmid}/status/{action}"}

	epLXCList   = endpoint{"GET", "/nodes/{node}/lxc"}
	epLXCConfig = endpoint{"GET", "/nodes/{node}/lxc/{vmid}/config"}
	epLXCStatus = endpoint{"GET", "/nodes/{node}/lxc/{vmid}/status/current"}
	epLXCAction = endpoint{"POST", "/nodes/{node}/lxc/{vmid}/status/{action}"}

	epLXCCreate = endpoint{"POST", "/nodes/{node}/lxc"}
	epLXCDelete = endpoint{"DELETE", "/nodes/{node}/lxc/{vmid}"}
	epLXCUpdate = endpoint{"PUT", "/nodes/{node}/lxc/{vmid}/config"}
	epLXCClone  = endpoint{"POST", "/nodes/{node}/lxc/{vmid}/clone"}

	// Un conteneur n'a pas d'agent : PVE n'expose aucun « exec » REST pour LXC
	// comme il le fait pour QEMU. Le seul canal vers l'intérieur passe par la
	// console — termproxy fabrique un ticket + un port, vncwebsocket ouvre le
	// PTY par-dessus. Voir internal/pve/lxc_exec.go et stories/BACKLOG.md (PVX-074).
	epLXCTermproxy    = endpoint{"POST", "/nodes/{node}/lxc/{vmid}/termproxy"}
	epLXCVNCWebsocket = endpoint{"GET", "/nodes/{node}/lxc/{vmid}/vncwebsocket"}

	// Firewall PVE, la best practice sur Proxmox : le filtrage vit à
	// l'hyperviseur, par-guest, piloté par l'API — pas dans l'invité. Il ne
	// prend effet que si le firewall datacenter est activé ET la NIC porte
	// « firewall=1 » (posée via le config du guest). Voir internal/pve/firewall.go.
	epClusterFwOptions = endpoint{"GET", "/cluster/firewall/options"}
	epLXCFwOptions     = endpoint{"GET", "/nodes/{node}/lxc/{vmid}/firewall/options"}
	epLXCFwOptionsSet  = endpoint{"PUT", "/nodes/{node}/lxc/{vmid}/firewall/options"}
	epLXCFwRules       = endpoint{"GET", "/nodes/{node}/lxc/{vmid}/firewall/rules"}
	epLXCFwRuleCreate  = endpoint{"POST", "/nodes/{node}/lxc/{vmid}/firewall/rules"}
	epLXCFwRuleDelete  = endpoint{"DELETE", "/nodes/{node}/lxc/{vmid}/firewall/rules/{pos}"}
	epQemuFwOptions    = endpoint{"GET", "/nodes/{node}/qemu/{vmid}/firewall/options"}
	epQemuFwOptionsSet = endpoint{"PUT", "/nodes/{node}/qemu/{vmid}/firewall/options"}
	epQemuFwRules      = endpoint{"GET", "/nodes/{node}/qemu/{vmid}/firewall/rules"}
	epQemuFwRuleCreate = endpoint{"POST", "/nodes/{node}/qemu/{vmid}/firewall/rules"}
	epQemuFwRuleDelete = endpoint{"DELETE", "/nodes/{node}/qemu/{vmid}/firewall/rules/{pos}"}
	// Firewall de l'hôte lui-même : demande Sys.Modify sur /nodes/{node}, là où
	// les règles datacenter exigent Sys.Modify sur « / ».
	epNodeFwOptions    = endpoint{"GET", "/nodes/{node}/firewall/options"}
	epNodeFwRules      = endpoint{"GET", "/nodes/{node}/firewall/rules"}
	epNodeFwRuleCreate = endpoint{"POST", "/nodes/{node}/firewall/rules"}
	epNodeFwRuleDelete = endpoint{"DELETE", "/nodes/{node}/firewall/rules/{pos}"}
	epClusterIPSets    = endpoint{"GET", "/cluster/firewall/ipset"}
	epClusterIPSetNew  = endpoint{"POST", "/cluster/firewall/ipset"}
	epClusterIPSet     = endpoint{"GET", "/cluster/firewall/ipset/{name}"}
	epClusterIPSetAdd  = endpoint{"POST", "/cluster/firewall/ipset/{name}"}
	epClusterIPSetDel  = endpoint{"DELETE", "/cluster/firewall/ipset/{name}/{cidr}"}

	epNodeStorage    = endpoint{"GET", "/nodes/{node}/storage"}
	epStorageContent = endpoint{"GET", "/nodes/{node}/storage/{storage}/content"}
	epStorageDownURL = endpoint{"POST", "/nodes/{node}/storage/{storage}/download-url"}
	epStorageUpload  = endpoint{"POST", "/nodes/{node}/storage/{storage}/upload"}
	epStorageVolume  = endpoint{"DELETE", "/nodes/{node}/storage/{storage}/content/{volume}"}

	// Les DÉFINITIONS de stockage. Ce sont des endpoints de CLUSTER, sans
	// {node} : la déclaration vit dans /etc/pve/storage.cfg, répliquée à tout le
	// cluster. « epNodeStorage » juste au-dessus est une AUTRE chose — l'état
	// vivant d'un stockage vu par UN nœud, avec son remplissage et son
	// activité. Un stockage déclaré une fois apparaît sur chaque nœud ; le
	// supprimer ici le retire de tous.
	//
	// Le privilège n'est PAS « Sys.Modify » : les trois écritures exigent
	// « Datastore.Allocate » sur « /storage », que le rôle intégré
	// PVEDatastoreAdmin porte déjà. C'est une bonne nouvelle pour le moindre
	// privilège — contrairement à /cluster/backup, aucun rôle sur mesure n'est
	// nécessaire. Voir internal/pve/storagedef.go et PVX-078.
	epStorageDefs   = endpoint{"GET", "/storage"}
	epStorageDef    = endpoint{"GET", "/storage/{storage}"}
	epStorageDefNew = endpoint{"POST", "/storage"}
	epStorageDefSet = endpoint{"PUT", "/storage/{storage}"}
	epStorageDefDel = endpoint{"DELETE", "/storage/{storage}"}

	epNetwork       = endpoint{"GET", "/nodes/{node}/network"}
	epNetworkIface  = endpoint{"GET", "/nodes/{node}/network/{iface}"}
	epNetworkApply  = endpoint{"PUT", "/nodes/{node}/network"}
	epNetworkRevert = endpoint{"DELETE", "/nodes/{node}/network"}

	// APT du nœud. Lecture des dépôts et des versions = Sys.Audit ; tout le
	// reste, y compris la simple LISTE des mises à jour en attente, exige
	// Sys.Modify sur /nodes/{node} (PVE::API2::APT, « list_updates »). C'est
	// pour cela que « node updates » s'appuie d'abord sur /apt/versions, et
	// traite /apt/update comme un complément. Voir internal/pve/apt.go.
	epAptRepos      = endpoint{"GET", "/nodes/{node}/apt/repositories"}
	epAptRepoAdd    = endpoint{"PUT", "/nodes/{node}/apt/repositories"}
	epAptRepoChange = endpoint{"POST", "/nodes/{node}/apt/repositories"}
	epAptUpdates    = endpoint{"GET", "/nodes/{node}/apt/update"}
	epAptRefresh    = endpoint{"POST", "/nodes/{node}/apt/update"}
	epAptVersions   = endpoint{"GET", "/nodes/{node}/apt/versions"}

	epVZDump = endpoint{"POST", "/nodes/{node}/vzdump"}

	// Les jobs de sauvegarde PLANIFIÉS. Ils vivent au niveau CLUSTER, pas au
	// niveau nœud, contrairement au vzdump ponctuel juste au-dessus : la
	// définition est répliquée dans /etc/pve, et « node » n'y est qu'un filtre
	// d'exécution. Lecture = Sys.Audit sur /, écriture = Sys.Modify sur /.
	// Voir internal/pve/backupjob.go.
	// Lectures de « node audit » : qui a un second facteur, quel guest
	// n'appartient à aucun job de sauvegarde.
	epTFA         = endpoint{"GET", "/access/tfa"}
	epNotBackedUp = endpoint{"GET", "/cluster/backup-info/not-backed-up"}

	epBackupJobs   = endpoint{"GET", "/cluster/backup"}
	epBackupJobNew = endpoint{"POST", "/cluster/backup"}
	epBackupJob    = endpoint{"GET", "/cluster/backup/{id}"}
	epBackupJobSet = endpoint{"PUT", "/cluster/backup/{id}"}
	epBackupJobDel = endpoint{"DELETE", "/cluster/backup/{id}"}

	// Le sous-système de NOTIFICATION, au niveau CLUSTER. Il répond à la seule
	// question que /cluster/backup ne répond pas : qui apprend qu'un job a
	// échoué. Un nœud sort d'installation avec la seule cible « mail-to-root »,
	// qui poste dans la boîte locale de root@pam ; sur un lab sans MTA, les
	// échecs sont donc notifiés à un endroit que personne n'ouvre.
	//
	// Les cibles sont écrites par type (…/endpoints/webhook), mais LUES aussi
	// par une vue unifiée (…/targets) qui est la seule à répondre « qu'est-ce
	// qui est branché ». Voir internal/pve/notify.go et PVX-091.
	//
	// Privilèges : Sys.Audit sur / pour lire, Sys.Modify sur / pour écrire.
	// Donc PAS atteignable avec un token qui n'a Sys.Modify que sur
	// /nodes/{node} : c'est le piège de cette famille, et il rend un 403 qui
	// nomme « / » sans dire que le token, lui, était bon.
	epNotifyTargets    = endpoint{"GET", "/cluster/notifications/targets"}
	epNotifyTargetTest = endpoint{"POST", "/cluster/notifications/targets/{name}/test"}
	epNotifyWebhooks   = endpoint{"GET", "/cluster/notifications/endpoints/webhook"}
	epNotifyWebhookNew = endpoint{"POST", "/cluster/notifications/endpoints/webhook"}
	epNotifyWebhook    = endpoint{"GET", "/cluster/notifications/endpoints/webhook/{name}"}
	epNotifyWebhookDel = endpoint{"DELETE", "/cluster/notifications/endpoints/webhook/{name}"}
	epNotifyMatchers   = endpoint{"GET", "/cluster/notifications/matchers"}
	epNotifyMatcherNew = endpoint{"POST", "/cluster/notifications/matchers"}
	epNotifyMatcher    = endpoint{"GET", "/cluster/notifications/matchers/{name}"}
	epNotifyMatcherSet = endpoint{"PUT", "/cluster/notifications/matchers/{name}"}
	epNotifyMatcherDel = endpoint{"DELETE", "/cluster/notifications/matchers/{name}"}

	epTasks      = endpoint{"GET", "/nodes/{node}/tasks"}
	epTaskStatus = endpoint{"GET", "/nodes/{node}/tasks/{upid}/status"}
	epTaskLog    = endpoint{"GET", "/nodes/{node}/tasks/{upid}/log"}
)

// AllEndpoints is what the API-MAP coverage test walks.
var AllEndpoints = []endpoint{
	epAptRepos, epAptRepoAdd, epAptRepoChange, epAptUpdates, epAptRefresh, epAptVersions,
	epVersion,
	epNodes,
	epNodeStatus,
	epNodePower,
	epClusterStat,
	epNextID,
	epPermissions,
	epClusterRes,
	epUsers,
	epUserCreate,
	epUser,
	epRoles,
	epRole,
	epRoleCreate,
	epRoleUpdate,
	epRoleDelete,
	epACL,
	epACLUpdate,
	epTokens,
	epToken,
	epTokenCreate,
	epTokenDelete,
	epPools,
	epPoolCreate,
	epPoolUpdate,
	epPoolDelete,
	epQemuList,
	epQemuCreate,
	epQemuDelete,
	epQemuUpdate,
	epQemuClone,
	epQemuTemplate,
	epQemuResize,
	epQemuMigratePre,
	epQemuMigrate,
	epLXCMigratePre,
	epLXCMigrate,
	epQemuSnapshots,
	epQemuSnapCreate,
	epQemuSnapRollback,
	epQemuSnapDelete,
	epQemuAgentIfaces,
	epQemuAgentExec,
	epTicket,
	epQemuAgentStatus,
	epQemuAgentFileRead,
	epLXCSnapshots,
	epLXCSnapCreate,
	epLXCSnapRollback,
	epLXCSnapDelete,
	epQemuConfig,
	epQemuStatus,
	epQemuAction,
	epLXCList,
	epLXCConfig,
	epLXCStatus,
	epLXCAction,
	epLXCCreate,
	epLXCDelete,
	epLXCUpdate,
	epLXCClone,
	epLXCTermproxy,
	epLXCVNCWebsocket,
	epClusterFwOptions,
	epLXCFwOptions,
	epLXCFwOptionsSet,
	epLXCFwRules,
	epLXCFwRuleCreate,
	epLXCFwRuleDelete,
	epQemuFwOptions,
	epQemuFwOptionsSet,
	epQemuFwRules,
	epQemuFwRuleCreate,
	epQemuFwRuleDelete,
	epTFA,
	epNotBackedUp,
	epNodeFwOptions,
	epNodeFwRules,
	epNodeFwRuleCreate,
	epNodeFwRuleDelete,
	epClusterIPSets,
	epClusterIPSetNew,
	epClusterIPSet,
	epClusterIPSetAdd,
	epClusterIPSetDel,
	epNodeStorage,
	epStorageContent,
	epStorageDownURL,
	epStorageUpload,
	epStorageVolume,
	epStorageDefs,
	epStorageDef,
	epStorageDefNew,
	epStorageDefSet,
	epStorageDefDel,
	epNetwork,
	epNetworkIface,
	epNetworkApply,
	epNetworkRevert,
	epVZDump,
	epBackupJobs,
	epBackupJobNew,
	epBackupJob,
	epBackupJobSet,
	epBackupJobDel,
	epNotifyTargets,
	epNotifyTargetTest,
	epNotifyWebhooks,
	epNotifyWebhookNew,
	epNotifyWebhook,
	epNotifyWebhookDel,
	epNotifyMatchers,
	epNotifyMatcherNew,
	epNotifyMatcher,
	epNotifyMatcherDel,
	epTasks,
	epTaskStatus,
	epTaskLog,
}

// Path fills the {placeholders} in order.
//
// Only the two characters that would change the structure of the path are
// escaped. Everything else is deliberately left alone, because PVE compares
// some path segments byte for byte against what it stored — a UPID above all.
//
// url.PathEscape looked like the obvious choice, and it is wrong here: it
// percent-escapes '!', so the UPID of a task started by the token
// `automation@pve!pvectl` came back as "no such task". The task had been
// created; only the polling was broken, which is the most confusing shape a
// bug can take.
func (e endpoint) Path(args ...string) string {
	out := e.Pattern
	for _, arg := range args {
		open := strings.Index(out, "{")
		if open < 0 {
			break
		}
		closing := strings.Index(out[open:], "}")
		if closing < 0 {
			break
		}
		name := out[open : open+closing+1]
		out = out[:open] + pathValue(arg, greedyPlaceholder[name]) + out[open+closing+1:]
	}
	return out
}

// pathValue escapes only what would break the path: a literal percent, and a
// slash that would invent an extra segment — unless the placeholder is one
// PVE parses itself, in which case that extra segment is the point.
func pathValue(s string, greedy bool) string {
	s = strings.ReplaceAll(s, "%", "%25")
	if greedy {
		return s
	}
	return strings.ReplaceAll(s, "/", "%2F")
}

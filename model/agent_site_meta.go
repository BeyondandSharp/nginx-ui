package model

// AgentSiteMeta stores the per-site metadata a standalone agent node cannot
// keep itself: the description shown in the site list and whether the editor
// opens the site in advanced mode. It is keyed by the controller's node id and
// the site name, so metadata of different nodes never collides.
type AgentSiteMeta struct {
	Model
	NodeID      uint64 `json:"node_id" gorm:"uniqueIndex:idx_agent_site_meta_node_name"`
	Name        string `json:"name" gorm:"uniqueIndex:idx_agent_site_meta_node_name"`
	Description string `json:"description"`
	Advanced    bool   `json:"advanced"`
}

// AgentUpstreamSocket stores whether the upstream availability checker probes
// one socket of a standalone agent node. A missing row means enabled, so a
// newly discovered socket is probed without writing a row first. The access
// layer applies that default; the column has no database default because GORM
// would then ignore an explicit false on insert.
type AgentUpstreamSocket struct {
	Model
	NodeID  uint64 `json:"node_id" gorm:"uniqueIndex:idx_agent_upstream_socket_node_socket"`
	Socket  string `json:"socket" gorm:"uniqueIndex:idx_agent_upstream_socket_node_socket"`
	Enabled bool   `json:"enabled"`
}

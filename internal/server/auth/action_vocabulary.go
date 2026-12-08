package auth

// The action vocabulary (ADR 0101 decision 1). A new action is appended to both
// lists; an action is never removed or renamed.
const (
	// NoAction is the zero Action: no action at all.
	NoAction Action = iota
	ActionDeploymentsRead
	ActionDeploymentsCreate
	ActionDeploymentsUpdate
	ActionDeploymentsOperate
	ActionDeploymentsDelete

	ActionInstancesRead
	ActionInstancesOperate

	ActionBenchmarksRead
	ActionBenchmarksRun
	ActionBenchmarksDelete

	ActionBatchesRead
	ActionBatchesSubmit
	ActionBatchesReadAll
	ActionBatchesCreate
	ActionBatchesCancel

	ActionAPIKeysRead
	ActionAPIKeysManage
	ActionAPIKeysManageAll

	ActionUsageRead
	ActionUsageReadKeys

	ActionMonitorRead

	ActionLogsRead

	ActionPlaygroundUse

	ActionAIAsk

	ActionMCPCall

	ActionUsersRead
	ActionUsersManage

	ActionPlatformTokensManage

	ActionAuditRead

	ActionHeldActionsRead
	ActionHeldActionsCancel
	ActionHeldActionsCollect
	ActionHeldActionsDecide

	ActionLimitsRead

	ActionTenantsManage

	ActionModelsRead
	ActionModelsCreate
	ActionModelsUpdate
	ActionModelsDistribute
	ActionModelsDelete

	ActionImagesRead
	ActionImagesDistribute
	ActionImagesManage

	ActionTemplatesRead
	ActionTemplatesManage

	ActionNodesRead
	ActionNodesUpdate
	ActionNodesOperate
	ActionNodesDelete
	ActionNodesEnroll
	ActionNodesAccess
	ActionNodesTerminal

	ActionFleetRead

	ActionClustersRead
	ActionClustersManage

	ActionAgentUpgradesRead
	ActionAgentUpgradesManage

	ActionPullRead
	ActionPullManage

	ActionStoragesRead
	ActionStoragesManage
	ActionStoragesFiles

	ActionNetworksRead
	ActionNetworksManage
	ActionNetworksTest

	ActionPullCredentialsManage

	ActionPriorityClassesRead
	ActionPriorityClassesManage
	ActionPriorityClassesAssign

	ActionProvidersRead
	ActionProvidersManage
	ActionProvidersInstances

	ActionSettingsRead
	ActionSettingsManage

	ActionAIConfigure

	ActionMCPConfigure

	ActionServerUpgrade
	ActionServerConfigure

	ActionDiagnosticsManage

	ActionPluginsRead
	ActionPluginsManage

	ActionAuditVerify
)

var actionVocabulary = [...]actionDef{
	ActionDeploymentsRead:       {"deployments.read", ScopeTenant, LevelMember},
	ActionDeploymentsCreate:     {"deployments.create", ScopeTenant, LevelMember},
	ActionDeploymentsUpdate:     {"deployments.update", ScopeTenant, LevelMember},
	ActionDeploymentsOperate:    {"deployments.operate", ScopeTenant, LevelMember},
	ActionDeploymentsDelete:     {"deployments.delete", ScopeTenant, LevelMember},
	ActionInstancesRead:         {"instances.read", ScopeTenant, LevelMember},
	ActionInstancesOperate:      {"instances.operate", ScopeTenant, LevelMember},
	ActionBenchmarksRead:        {"benchmarks.read", ScopeTenant, LevelMember},
	ActionBenchmarksRun:         {"benchmarks.run", ScopeTenant, LevelMember},
	ActionBenchmarksDelete:      {"benchmarks.delete", ScopeTenant, LevelMember},
	ActionBatchesRead:           {"batches.read", ScopeTenant, LevelMember},
	ActionBatchesSubmit:         {"batches.submit", ScopeTenant, LevelMember},
	ActionBatchesReadAll:        {"batches.read_all", ScopeTenant, LevelAdmin},
	ActionBatchesCreate:         {"batches.create", ScopeTenant, LevelAdmin},
	ActionBatchesCancel:         {"batches.cancel", ScopeTenant, LevelAdmin},
	ActionAPIKeysRead:           {"apikeys.read", ScopeTenant, LevelMember},
	ActionAPIKeysManage:         {"apikeys.manage", ScopeTenant, LevelMember},
	ActionAPIKeysManageAll:      {"apikeys.manage_all", ScopeTenant, LevelAdmin},
	ActionUsageRead:             {"usage.read", ScopeTenant, LevelMember},
	ActionUsageReadKeys:         {"usage.read_keys", ScopeTenant, LevelMember},
	ActionMonitorRead:           {"monitor.read", ScopeTenant, LevelMember},
	ActionLogsRead:              {"logs.read", ScopeTenant, LevelMember},
	ActionPlaygroundUse:         {"playground.use", ScopeTenant, LevelMember},
	ActionAIAsk:                 {"ai.ask", ScopeTenant, LevelMember},
	ActionMCPCall:               {"mcp.call", ScopeTenant, LevelMember},
	ActionUsersRead:             {"users.read", ScopeTenant, LevelAdmin},
	ActionUsersManage:           {"users.manage", ScopeTenant, LevelAdmin},
	ActionPlatformTokensManage:  {"platform_tokens.manage", ScopeTenant, LevelMember},
	ActionAuditRead:             {"audit.read", ScopeTenant, LevelAdmin},
	ActionHeldActionsRead:       {"held_actions.read", ScopeTenant, LevelMember},
	ActionHeldActionsCancel:     {"held_actions.cancel", ScopeTenant, LevelMember},
	ActionHeldActionsCollect:    {"held_actions.collect", ScopeTenant, LevelMember},
	ActionHeldActionsDecide:     {"held_actions.decide", ScopeTenant, LevelAdmin},
	ActionLimitsRead:            {"limits.read", ScopeTenant, LevelMember},
	ActionTenantsManage:         {"tenants.manage", ScopePlatform, LevelAdmin},
	ActionModelsRead:            {"models.read", ScopeCatalog, LevelMember},
	ActionModelsCreate:          {"models.create", ScopePlatform, LevelMember},
	ActionModelsUpdate:          {"models.update", ScopePlatform, LevelMember},
	ActionModelsDistribute:      {"models.distribute", ScopePlatform, LevelMember},
	ActionModelsDelete:          {"models.delete", ScopePlatform, LevelAdmin},
	ActionImagesRead:            {"images.read", ScopeCatalog, LevelMember},
	ActionImagesDistribute:      {"images.distribute", ScopePlatform, LevelMember},
	ActionImagesManage:          {"images.manage", ScopePlatform, LevelAdmin},
	ActionTemplatesRead:         {"templates.read", ScopeCatalog, LevelMember},
	ActionTemplatesManage:       {"templates.manage", ScopePlatform, LevelAdmin},
	ActionNodesRead:             {"nodes.read", ScopePlatform, LevelMember},
	ActionNodesUpdate:           {"nodes.update", ScopePlatform, LevelMember},
	ActionNodesOperate:          {"nodes.operate", ScopePlatform, LevelMember},
	ActionNodesDelete:           {"nodes.delete", ScopePlatform, LevelMember},
	ActionNodesEnroll:           {"nodes.enroll", ScopePlatform, LevelAdmin},
	ActionNodesAccess:           {"nodes.access", ScopePlatform, LevelAdmin},
	ActionNodesTerminal:         {"nodes.terminal", ScopePlatform, LevelAdmin},
	ActionFleetRead:             {"fleet.read", ScopePlatform, LevelMember},
	ActionClustersRead:          {"clusters.read", ScopePlatform, LevelMember},
	ActionClustersManage:        {"clusters.manage", ScopePlatform, LevelAdmin},
	ActionAgentUpgradesRead:     {"agent_upgrades.read", ScopePlatform, LevelMember},
	ActionAgentUpgradesManage:   {"agent_upgrades.manage", ScopePlatform, LevelAdmin},
	ActionPullRead:              {"pull.read", ScopePlatform, LevelMember},
	ActionPullManage:            {"pull.manage", ScopePlatform, LevelAdmin},
	ActionStoragesRead:          {"storages.read", ScopePlatform, LevelMember},
	ActionStoragesManage:        {"storages.manage", ScopePlatform, LevelAdmin},
	ActionStoragesFiles:         {"storages.files", ScopePlatform, LevelAdmin},
	ActionNetworksRead:          {"networks.read", ScopePlatform, LevelMember},
	ActionNetworksManage:        {"networks.manage", ScopePlatform, LevelAdmin},
	ActionNetworksTest:          {"networks.test", ScopePlatform, LevelAdmin},
	ActionPullCredentialsManage: {"pull_credentials.manage", ScopePlatform, LevelAdmin},
	ActionPriorityClassesRead:   {"priority_classes.read", ScopePlatform, LevelMember},
	ActionPriorityClassesManage: {"priority_classes.manage", ScopePlatform, LevelAdmin},
	ActionPriorityClassesAssign: {"priority_classes.assign", ScopePlatform, LevelAdmin},
	ActionProvidersRead:         {"providers.read", ScopePlatform, LevelMember},
	ActionProvidersManage:       {"providers.manage", ScopePlatform, LevelMember},
	ActionProvidersInstances:    {"providers.instances", ScopePlatform, LevelMember},
	ActionSettingsRead:          {"settings.read", ScopePlatform, LevelMember},
	ActionSettingsManage:        {"settings.manage", ScopePlatform, LevelAdmin},
	ActionAIConfigure:           {"ai.configure", ScopePlatform, LevelMember},
	ActionMCPConfigure:          {"mcp.configure", ScopePlatform, LevelAdmin},
	ActionServerUpgrade:         {"server.upgrade", ScopePlatform, LevelAdmin},
	ActionServerConfigure:       {"server.configure", ScopePlatform, LevelAdmin},
	ActionDiagnosticsManage:     {"diagnostics.manage", ScopePlatform, LevelAdmin},
	ActionPluginsRead:           {"plugins.read", ScopePlatform, LevelAdmin},
	ActionPluginsManage:         {"plugins.manage", ScopePlatform, LevelAdmin},
	ActionAuditVerify:           {"audit.verify", ScopePlatform, LevelAdmin},
}

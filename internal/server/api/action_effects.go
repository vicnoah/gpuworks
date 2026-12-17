package api

import (
	"gpuworks.ai/gpuworks/internal/server/aihelper"
	"gpuworks.ai/gpuworks/internal/server/auth"
)

// Action effects (docs/adr/0133-assistant-and-token-changes-by-effect.md,
// 2026-12-10 supplement): the most each action of the vocabulary does,
// what a platform token's scope must reach for the caller to be offered
// the action (auth.Claims.Offers: the console manifest's actions and the
// DTO action fields). A request is still judged by its own route
// (routeEffect); this only decides what is offered.
//
// Every action has a row; TestEveryActionHasADeclaredEffect fails on one
// that has none. A row is the most its core routes do - each method as
// routeEffect judges it, a route of any method counted for every method
// routeEffects lists for its pattern, and credentialReads - and why is
// empty. An action whose routes do not show what it does - a handler asks
// for it on part of a request, its writes are /v1 routes, a GET acts, or
// its routes are not added yet - declares more and says why. A row is
// never below its routes (TestDeclaredActionEffectsAreNotBelowTheirRoutes).
type actionEffectRow struct {
	effect aihelper.Effect
	why    string
}

var actionEffectTable = map[auth.Action]actionEffectRow{
	auth.ActionDeploymentsRead:       {effectRead, ""},
	auth.ActionDeploymentsCreate:     {effectRecoverable, ""},
	auth.ActionDeploymentsUpdate:     {effectIrreversible, ""},
	auth.ActionDeploymentsOperate:    {effectRecoverable, ""},
	auth.ActionDeploymentsDelete:     {effectIrreversible, ""},
	auth.ActionInstancesRead:         {effectRead, ""},
	auth.ActionInstancesOperate:      {effectRecoverable, ""},
	auth.ActionBenchmarksRead:        {effectRead, ""},
	auth.ActionBenchmarksRun:         {effectRecoverable, ""},
	auth.ActionBenchmarksDelete:      {effectIrreversible, ""},
	auth.ActionBatchesRead:           {effectRead, ""},
	auth.ActionBatchesSubmit:         {effectIrreversible, "its writes are the /v1 batch routes (batch.V1RouteActions): they delete files and cancel batches, as the console's irreversible cancel does"},
	auth.ActionBatchesReadAll:        {effectRead, "a handler asks for it on part of a read: every account's batches"},
	auth.ActionBatchesCreate:         {effectRecoverable, ""},
	auth.ActionBatchesCancel:         {effectIrreversible, ""},
	auth.ActionAPIKeysRead:           {effectRead, ""},
	auth.ActionAPIKeysManage:         {effectIrreversible, ""},
	auth.ActionAPIKeysManageAll:      {effectIrreversible, "a handler asks for it on part of the apikeys.manage routes, for another account's keys: it mints and deletes credentials as they do"},
	auth.ActionUsageRead:             {effectRead, ""},
	auth.ActionUsageReadKeys:         {effectRead, ""},
	auth.ActionMonitorRead:           {effectRead, ""},
	auth.ActionLogsRead:              {effectRead, ""},
	auth.ActionPlaygroundUse:         {effectIrreversible, ""},
	auth.ActionAIAsk:                 {effectRead, ""},
	auth.ActionMCPCall:               {effectRead, ""},
	auth.ActionUsersRead:             {effectRead, ""},
	auth.ActionUsersManage:           {effectIrreversible, ""},
	auth.ActionPlatformTokensManage:  {effectIrreversible, ""},
	auth.ActionAuditRead:             {effectRead, "its routes are not added yet (ADR 0104): it reads audit events"},
	auth.ActionHeldActionsRead:       {effectRead, "its routes are not added yet (ADR 0105): it reads held actions"},
	auth.ActionHeldActionsCancel:     {effectIrreversible, "its route is not added yet (ADR 0105): a cancelled held action is not put back"},
	auth.ActionHeldActionsCollect:    {effectIrreversible, "its route is not added yet (ADR 0105): collecting runs the approved write, whatever it is"},
	auth.ActionHeldActionsDecide:     {effectIrreversible, "its route is not added yet (ADR 0105): approving runs another account's write"},
	auth.ActionLimitsRead:            {effectRead, ""},
	auth.ActionTenantsManage:         {effectIrreversible, ""},
	auth.ActionModelsRead:            {effectRead, ""},
	auth.ActionModelsCreate:          {effectRecoverable, ""},
	auth.ActionModelsUpdate:          {effectRecoverable, ""},
	auth.ActionModelsDistribute:      {effectRecoverable, ""},
	auth.ActionModelsDelete:          {effectIrreversible, ""},
	auth.ActionImagesRead:            {effectRead, ""},
	auth.ActionImagesDistribute:      {effectRecoverable, ""},
	auth.ActionImagesManage:          {effectIrreversible, ""},
	auth.ActionTemplatesRead:         {effectRead, ""},
	auth.ActionTemplatesManage:       {effectIrreversible, ""},
	auth.ActionNodesRead:             {effectRead, ""},
	auth.ActionNodesUpdate:           {effectRecoverable, ""},
	auth.ActionNodesOperate:          {effectIrreversible, ""},
	auth.ActionNodesDelete:           {effectIrreversible, ""},
	auth.ActionNodesEnroll:           {effectIrreversible, ""},
	auth.ActionNodesAccess:           {effectIrreversible, ""},
	auth.ActionNodesTerminal:         {effectIrreversible, "its routes are GETs, and one upgrades to a root shell on the node or a container"},
	auth.ActionFleetRead:             {effectRead, ""},
	auth.ActionClustersRead:          {effectRead, ""},
	auth.ActionClustersManage:        {effectIrreversible, ""},
	auth.ActionAgentUpgradesRead:     {effectRead, ""},
	auth.ActionAgentUpgradesManage:   {effectIrreversible, ""},
	auth.ActionPullRead:              {effectRead, ""},
	auth.ActionPullManage:            {effectIrreversible, ""},
	auth.ActionStoragesRead:          {effectRead, ""},
	auth.ActionStoragesManage:        {effectIrreversible, ""},
	auth.ActionStoragesFiles:         {effectIrreversible, ""},
	auth.ActionNetworksRead:          {effectRead, ""},
	auth.ActionNetworksManage:        {effectIrreversible, ""},
	auth.ActionNetworksTest:          {effectRecoverable, ""},
	auth.ActionPullCredentialsManage: {effectIrreversible, ""},
	auth.ActionPriorityClassesRead:   {effectRead, ""},
	auth.ActionPriorityClassesManage: {effectIrreversible, ""},
	auth.ActionPriorityClassesAssign: {effectRecoverable, ""},
	auth.ActionProvidersRead:         {effectRead, ""},
	auth.ActionProvidersManage:       {effectIrreversible, ""},
	auth.ActionProvidersInstances:    {effectIrreversible, ""},
	auth.ActionSettingsRead:          {effectRead, ""},
	auth.ActionSettingsManage:        {effectIrreversible, ""},
	auth.ActionAIConfigure:           {effectIrreversible, ""},
	auth.ActionMCPConfigure:          {effectIrreversible, ""},
	auth.ActionServerUpgrade:         {effectIrreversible, ""},
	auth.ActionServerConfigure:       {effectIrreversible, ""},
	auth.ActionDiagnosticsManage:     {effectIrreversible, ""},
	auth.ActionPluginsRead:           {effectRead, ""},
	auth.ActionPluginsManage:         {effectIrreversible, ""},
	auth.ActionAuditVerify:           {effectRead, "its route is not added yet (ADR 0104): verifying the chain changes nothing"},
}

// actionEffect is what act does at most: its row in actionEffectTable. An
// action without a row is irreversible, as an unlisted route is: an offer
// never reaches further because a row was forgotten.
func actionEffect(act auth.Action) aihelper.Effect {
	if row, ok := actionEffectTable[act]; ok {
		return row.effect
	}
	return effectIrreversible
}

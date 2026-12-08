package api

import (
	"net/http"
	"regexp"

	"gpuworks.ai/gpuworks/internal/server/api/dto"
	"gpuworks.ai/gpuworks/internal/server/auth"
	"gpuworks.ai/gpuworks/internal/server/featuregate"
)

// consoleManifest answers GET /console/manifest: the edition, the declared
// features' availability, the extensions' menu entries the viewer's features
// leave visible, the banners for this viewer, and the core actions the
// viewer may take (its role ceiling less the action restrictions, ADR 0101
// decision 11).
func (a *apiHandlers) consoleManifest(w http.ResponseWriter, r *http.Request) {
	ext := a.d.Extensions
	out := dto.ConsoleManifest{Edition: ext.Edition, Features: []dto.ConsoleFeature{}, Nav: []dto.NavContribution{}, Banners: []dto.ConsoleBanner{}, Actions: []string{}}
	if out.Edition == "" {
		out.Edition = "community"
	}
	for _, s := range ext.Features.States() {
		out.Features = append(out.Features, consoleFeature(s))
	}
	for _, n := range a.extensionNav {
		if n.Feature != "" && ext.Features.Access(featuregate.Key(n.Feature)) == featuregate.Hidden {
			continue
		}
		out.Nav = append(out.Nav, n)
	}
	claims, signedIn := a.claimsFromRequest(r)
	if signedIn {
		out.Actions = claims.Actions()
	}
	for _, b := range ext.Banners {
		for _, banner := range b.Banners(r.Context(), claims) {
			if banner.ID == "" || banner.Message.Code == "" {
				continue
			}
			switch banner.Severity {
			case "info", "warning", "danger":
			default:
				banner.Severity = "info"
			}
			// A key the console could not store safely makes the banner
			// one that cannot be acknowledged, never one that is hidden.
			if banner.AckKey != "" && !bannerAckKey.MatchString(banner.AckKey) {
				banner.AckKey = ""
			}
			out.Banners = append(out.Banners, banner)
		}
	}
	if limit, access := a.consolePlatform(); limit != nil {
		out.Platform = &dto.ConsolePlatform{Access: access,
			Message: dto.ProductMessage{Code: limit.Notice.Code(), Params: limit.Notice.Params(), Message: limit.Notice.Error()}}
		// The page that lifts the limit manages plugins; anyone else is
		// told of the limit and offered nothing to open.
		if claims.May(auth.ActionPluginsManage) {
			out.Platform.Link = limit.Link
		}
		if limit.Action != nil && out.Platform.Link != "" {
			out.Platform.Action = &dto.ProductMessage{Code: limit.Action.Code(), Params: limit.Action.Params(), Message: limit.Action.Error()}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// BannerAckKeyPattern is the grammar of dto.ConsoleBanner.AckKey: up to 128
// letters, digits and "._:-", starting with a letter or digit.
const BannerAckKeyPattern = `^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`

var bannerAckKey = regexp.MustCompile(BannerAckKeyPattern)

func consoleFeature(s featuregate.State) dto.ConsoleFeature {
	f := dto.ConsoleFeature{Key: string(s.Key), Access: s.Access.String(), Presentation: s.Presentation.String(), Limits: []dto.FeatureLimit{}}
	if s.Access != featuregate.Full {
		f.Link = s.Link
	}
	if s.Notice != nil {
		f.Message = &dto.ProductMessage{Code: s.Notice.Code(), Params: s.Notice.Params(), Message: s.Notice.Error()}
	}
	for _, l := range s.Limits {
		limit := dto.FeatureLimit{Dim: l.Dim}
		if !l.Unlimited {
			limit.Max = &l.Max
		}
		f.Limits = append(f.Limits, limit)
	}
	return f
}

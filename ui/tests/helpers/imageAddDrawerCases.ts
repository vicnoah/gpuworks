import { zhImages } from "./imagesHarness.ts";

// Shared by the image add drawer tests (imageAddDrawerCustom, imageAddDrawerCommunity,
// imageAddDrawerEngines): each file keeps its own DOM and cleanup hooks through
// imageAddDrawerHarness.tsx and stays within the per-file runtime budget.

export const c = zhImages.import.community;

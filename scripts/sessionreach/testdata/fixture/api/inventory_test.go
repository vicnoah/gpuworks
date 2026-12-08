package api

// fullRouteInventory is what chi.Walk lists for the fixture's router, with
// the actions the real inventory notes beside some routes.
const fullRouteInventory = `
CONNECT /v1/*
DELETE /v1/*
GET /api/assert
GET /api/captured
GET /api/closure
GET /api/display [action=fixture.read]
GET /api/extra
GET /api/foreign
GET /api/group
GET /api/helper
GET /api/interface
GET /api/local
GET /api/map
GET /api/method-value
GET /api/nil
GET /api/service
GET /api/stored
GET /api/unclassified
GET /api/whole
GET /healthz
GET /v1/*
HEAD /v1/*
OPTIONS /v1/*
PATCH /v1/*
POST /api/reenter
POST /api/session [action=fixture.write]
POST /v1/*
PUT /v1/*
QUERY /v1/*
TRACE /v1/*
`

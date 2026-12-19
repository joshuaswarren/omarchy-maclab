package server

// area is the group of api/openapi.yaml a route is in. A later ticket adds
// its routes to its own area, so that two tickets never write the same
// lines.
type area string

const (
	inFleet       area = "fleet"
	inJobs        area = "jobs"
	inReports     area = "reports"
	inPerformance area = "performance"
	inPeople      area = "people"
	inAccount     area = "account"
	inLending     area = "lending"
	inReleases    area = "releases"
	inStatus      area = "status"
	inLive        area = "live"
)

// media is the kind of an answer that is no JSON of a Go type.
type media string

const (
	plainText media = "text/plain"
	// anyJSON is JSON that labd writes from no Go type, so its shape is told
	// nowhere: the exports of the public results.
	anyJSON media = "application/json"
)

// oneOf are the Go types of an answer that has more than one shape.
type oneOf []any

// webRoute is what api/openapi.yaml says of one route the lab's web calls.
type webRoute struct {
	route string // as it is registered
	area  area
	says  string   // what it does, in one line
	query []string // the query it reads
	takes any      // the body it reads, as its Go type
	gives any      // its answer: a Go value, oneOf them, or a media
	tells []string // the headers of its answer that say more
	relay bool     // a GET the web's read relay passes on for a browser
	// refuses is a kind of viewer the route's reach lets in and its handler
	// never does.
	refuses string
}

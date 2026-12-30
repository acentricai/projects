package api

// ClientHeader carries the label of the client: the ID that Gateway gave to a
// paired device. It has 1 to 64 letters, digits, "-" or "_", is never used again
// and gives no rights. Gateway removes it from what a browser sends and sets its
// own. Something started and not finished yet, such as a sign-in, is visible only
// to the client that started it.
const ClientHeader = "Projects-Client"

// Gateway calls this after it has blocked a removed device and ended its requests.
// Success means that nothing pending is left under the label, also if there was
// nothing. After any other answer, call it again.
var clientRoutes = []Route{
	{Method: "DELETE", Path: "/v1/clients/{client}", For: Front},
}

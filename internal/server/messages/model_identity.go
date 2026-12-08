package messages

// What the platform derived about a directory registered from a node
// (inferencecatalog.LocalDirectoryIdentity). Not a failure: the preview carries
// it as source_id_hint, and the Error prefix is what every product code the
// console translates is declared under.
const (
	// ErrorLocalModelIDFromDirectoryName: the model ID was taken from the
	// directory name {directory}, and the catalog has one repository by that
	// name, {repo}. It is suggested, not filled in.
	ErrorLocalModelIDFromDirectoryName = "LOCAL_MODEL_ID_FROM_DIRECTORY_NAME"
)

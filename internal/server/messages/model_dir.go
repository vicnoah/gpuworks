package messages

// ErrorModelDirectoryRejected: a node directory chosen for registration did
// not pass the registration check. Param findings lists every finding
// (check, status, path, detail); status fail marks those that refused
// the directory. Param forceable says whether retrying with force would
// register it; the console offers forced registration only then.
const ErrorModelDirectoryRejected = "MODEL_DIRECTORY_REJECTED"

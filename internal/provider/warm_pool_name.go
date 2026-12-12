package provider

import "regexp"

// warmPoolNamePattern is the grammar of a warm pool name, which the backend enforces when a pool
// is created: up to 63 lowercase letters, digits and hyphens, starting and ending with a letter
// or digit. The anyscale_warm_pool resource validates its name with it, and a node's warm_pool,
// which can only name an existing pool, with the same rule.
var warmPoolNamePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// warmPoolNameRule states warmPoolNamePattern in words, for validator and diagnostic messages.
const warmPoolNameRule = "must be up to 63 lowercase letters, digits and hyphens, starting and ending with a letter or digit"

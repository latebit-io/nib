module github.com/latebit-io/nib/agent

go 1.27

// The sibling require names a real release tag.
require github.com/latebit-io/nib/ai v0.26.0

// For monorepo development; consumers resolve the require above.
replace github.com/latebit-io/nib/ai => ../ai

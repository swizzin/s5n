package apply

// applied.go is the one answer to "would this run move anything": the rule Run stops
// at when a plan's record is finished. It reads the host and writes nothing, so a
// caller can ask before it builds an environment or renders a release.

// Applied reports whether an earlier run of this plan finished, so this run would
// move nothing. It reads the same record Run does and writes nothing; Env needs only
// ConfigRoot and PUID.
func Applied(planBytes []byte, env Env) (bool, error) {
	root, err := openRoot(env.ConfigRoot, env)
	if err != nil {
		return false, err
	}
	defer root.Close()
	st, err := loadState(root, stateName(PlanID(planBytes)))
	if err != nil {
		return false, err
	}
	return st.Finished(), nil
}

	// Always: the call below would empty every setting the object leaves out.
	if created, err := rm.takeOver(ctx, desired); err != nil || created != nil {
		return created, err
	}

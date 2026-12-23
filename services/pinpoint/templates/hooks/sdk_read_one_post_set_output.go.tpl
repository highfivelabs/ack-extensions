	if ko.Spec.Tags, err = tagsync.Read(ctx, rm.sdkapi, rm.metrics, ko.Status.ACKResourceMetadata); err != nil {
		return nil, err
	}

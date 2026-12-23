	if delta.DifferentAt("Spec.Tags") {
		if err := tagsync.Tags(ctx, rm.sdkapi, rm.metrics, latest.ko.Status.ACKResourceMetadata, desired.ko.Spec.Tags, latest.ko.Spec.Tags); err != nil {
			return nil, err
		}
	}
	if !delta.DifferentExcept("Spec.Tags") {
		return desired, nil
	}

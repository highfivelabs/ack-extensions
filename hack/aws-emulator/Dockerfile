# Copyright 2026 High Five Labs
# SPDX-License-Identifier: Apache-2.0
#
# AWS Emulator (github.com/aws/aws-emulator) at the version
# hack/aws-emulator.sh pins, in a container, with emuproxy beside it: the
# way to run it on macOS, where the package does not install, and the same
# image on Linux for the kind-based runs (hack/aws-emulator/run.sh). AWS
# publishes no image; its own recipe installs the Linux package, as this
# does through the same script, so the pin and the signature check are the
# script's. The build context is made by hack/aws-emulator/run.sh.
FROM public.ecr.aws/ubuntu/ubuntu:24.04
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl gnupg \
    && rm -rf /var/lib/apt/lists/*
ARG AWS_EMULATOR_VERSION
COPY aws-emulator.sh /usr/local/bin/install-aws-emulator
RUN apt-get update && AWS_EMULATOR_VERSION="${AWS_EMULATOR_VERSION}" install-aws-emulator \
    && rm -rf /var/lib/apt/lists/*
COPY emuproxy entrypoint.sh /usr/local/bin/
RUN mkdir -p /home/emulator && chown 1000:1000 /home/emulator
USER 1000
ENV HOME=/home/emulator EMULATOR_TELEMETRY=off \
    HTTP_PROXY=http://127.0.0.1:9 HTTPS_PROXY=http://127.0.0.1:9 NO_PROXY=127.0.0.1,localhost
ENTRYPOINT ["entrypoint.sh"]

# Copyright 2026 Google, Inc. All rights reserved.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

# An image that is not the kaniko image, with the kaniko executor copied in,
# to test that kaniko builds correctly in any image with --root-dir and never
# changes the image it runs in. The "kaniko" build context is the executor
# image, for example:
#
#   docker buildx build --build-context kaniko=docker-image://kaniko-executor:test \
#     -t kaniko-any-image hack/any-image
ARG BASE=ubuntu:24.04
FROM kaniko AS kaniko

FROM ${BASE}
COPY --from=kaniko /kaniko/executor /usr/local/bin/kaniko-executor
COPY --from=kaniko /kaniko/ssl/certs/ /usr/local/share/kaniko/certs/
ENV SSL_CERT_DIR=/usr/local/share/kaniko/certs
COPY entrypoint.sh /usr/local/bin/kaniko-in-any-image
ENTRYPOINT ["/usr/local/bin/kaniko-in-any-image"]

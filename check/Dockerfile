# The image check pods run: bash, kubectl and jq, nothing else. The controller mounts the script
# and runs it as the command; kubectl authenticates with the pod's service account token, or, in an
# apply pod, with the requester's kubeconfig at $KUBECONFIG.
FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

ARG TARGETARCH
ARG KUBECTL_VERSION=v1.37.4
# The checksum of the kubectl binary of that version, per architecture, as published next to it on dl.k8s.io. A new
# kubectl version means new values here (curl -fsSL https://dl.k8s.io/release/<version>/bin/linux/<arch>/kubectl.sha256).
ARG KUBECTL_SHA256_AMD64=dbb78632a3ce9f64c5dbe98bf4200d3063ef67f806745cdf95caf0e1497f4ca8
ARG KUBECTL_SHA256_ARM64=266da77a984d697e61062c7e37ddfee81b95804913ea7e564a9188a04784d871

RUN apk add --no-cache bash jq ca-certificates \
 && apk add --no-cache --virtual .fetch curl \
 && case "${TARGETARCH}" in amd64) sum="${KUBECTL_SHA256_AMD64}" ;; arm64) sum="${KUBECTL_SHA256_ARM64}" ;; *) echo "no kubectl checksum for ${TARGETARCH}" >&2; exit 1 ;; esac \
 && curl -fsSLo /usr/local/bin/kubectl "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/${TARGETARCH}/kubectl" \
 && echo "${sum}  /usr/local/bin/kubectl" | sha256sum -c - \
 && chmod 0755 /usr/local/bin/kubectl \
 && apk del .fetch \
 && rm -f /usr/bin/wget /usr/bin/nc /usr/bin/telnet /usr/bin/ftpget /usr/bin/ftpput /usr/bin/tftp

USER 65532:65532
WORKDIR /tmp

CMD ["bash"]

# The image check pods run: bash, kubectl and jq, nothing else. The controller mounts the script
# and runs it as the command; kubectl authenticates with the pod's service account token, or, in an
# apply pod, with the requester's kubeconfig at $KUBECONFIG.
FROM alpine:3.25.1@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

ARG TARGETARCH
ARG KUBECTL_VERSION=v1.35.3

RUN apk add --no-cache bash jq ca-certificates \
 && apk add --no-cache --virtual .fetch curl \
 && curl -fsSLo /usr/local/bin/kubectl "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/${TARGETARCH}/kubectl" \
 && echo "$(curl -fsSL "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/${TARGETARCH}/kubectl.sha256")  /usr/local/bin/kubectl" | sha256sum -c - \
 && chmod 0755 /usr/local/bin/kubectl \
 && apk del .fetch \
 && rm -f /usr/bin/wget /usr/bin/nc /usr/bin/telnet /usr/bin/ftpget /usr/bin/ftpput /usr/bin/tftp

USER 65532:65532
WORKDIR /tmp

CMD ["bash"]

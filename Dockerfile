# Built from a binary made by `make image`, which cross-compiles outside
# Docker so the image needs no Go toolchain or module downloads.
FROM gcr.io/distroless/static-debian12:nonroot
ARG TARGETARCH
COPY bin/linux-${TARGETARCH}/bonded /bonded
USER 65532:65532
ENTRYPOINT ["/bonded"]

FROM golang:1.26.12-alpine@sha256:4d2cf55d41880773be5cf6ad35fbdd53d3555d44e476a7892594482eac973bbe AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY cmd/afterlink ./cmd/afterlink
COPY internal ./internal
ARG BUILD_TAGS=pgapp
RUN --network=none CGO_ENABLED=0 go build -tags="$BUILD_TAGS" -mod=readonly -trimpath -buildvcs=false -o /afterlink ./cmd/afterlink

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
RUN mkdir -m 0700 /library && chown 65532:65532 /library
COPY --from=build /afterlink /usr/local/bin/afterlink
USER 65532:65532
ENTRYPOINT ["afterlink"]
CMD ["serve", "--port", "18000"]

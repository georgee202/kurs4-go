FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY main.go .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/responder main.go

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/responder /responder
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/responder"]

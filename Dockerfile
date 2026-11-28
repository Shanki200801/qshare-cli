# Relay server image (used by Render). Build: docker build -t qshare-relay .
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /qshare-relay ./cmd/qshare-relay

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /qshare-relay /qshare-relay
ENV PORT=8080
EXPOSE 8080
ENTRYPOINT ["/qshare-relay"]

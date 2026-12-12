FROM node:22-alpine AS frontend
WORKDIR /src/web
COPY web/package*.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM golang:1.26-alpine AS backend
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY docs/embed.go docs/openapi-open-v1.yaml ./docs/
COPY cmd/ cmd/
COPY internal/ internal/
COPY web/embed.go web/embed.go
COPY --from=frontend /src/web/dist web/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/mcms ./cmd/mcms

FROM alpine:3.23
COPY --from=backend /out/mcms /usr/local/bin/mcms
USER 65532:65532
ENV MCMS_LISTEN=:8080
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/mcms"]

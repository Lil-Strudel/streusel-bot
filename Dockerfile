FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /streusel ./cmd/streusel

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.source=https://github.com/Lil-Strudel/streusel-bot
COPY --from=build /streusel /streusel
ENTRYPOINT ["/streusel"]
CMD ["serve"]

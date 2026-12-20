module github.com/cipherTing/sael/gateway

go 1.26

require (
	github.com/jackc/pgx/v5 v5.10.0
	github.com/redis/go-redis/v9 v9.22.0
)

require (
	github.com/cenkalti/backoff/v5 v5.0.3 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	go.uber.org/atomic v1.11.0 // indirect
	golang.org/x/text v0.29.0 // indirect
)

require (
	github.com/cipherTing/sael/cli v0.0.1-rc2
	github.com/cipherTing/sael/sdk v0.0.1-rc2
	github.com/coder/websocket v1.8.14
	github.com/klauspost/compress v1.20.5
	golang.org/x/mod v0.27.0
	golang.org/x/sync v0.17.0
	golang.org/x/sys v0.31.0
)

replace github.com/cipherTing/sael/sdk => ../sdk

replace github.com/cipherTing/sael/cli => ../cli

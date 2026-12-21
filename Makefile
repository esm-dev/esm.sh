run/cli/%:
	@go run main.go $* ${args}

run/server: config.json
	@go run -tags debug server/esmd/main.go --config=config.json

test/server:
	@./test/bootstrap.ts ${dir}

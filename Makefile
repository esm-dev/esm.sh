run/cli/add:
	@go run -tags debug main.go add ${args}

run/cli/tidy:
	@go run -tags debug main.go tidy

run/server: config.json
	@rm -rf .esmd/log
	@if [ -d .esmd/storage ]; then find .esmd/storage -mindepth 1 -maxdepth 1 ! -name websites ! -name websites.db -exec rm -rf {} +; fi
	@go run -tags debug server/esmd/main.go --config=config.json

test/server:
	@./test/bootstrap.ts ${dir}

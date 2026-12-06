run/cli/add:
	@go run -tags debug main.go add ${args}

run/cli/config:
	@go run -tags debug main.go config ${args}

run/cli/init:
	@go run -tags debug main.go init ${args}

run/cli/login:
	@go run -tags debug main.go login ${args}

run/cli/whoami:
	@go run -tags debug main.go whoami ${args}

run/cli/purge:
	@go run -tags debug main.go purge ${args}

run/cli/deploy:
	@go run -tags debug main.go deploy ${args}

run/cli/serve:
	@go run -tags debug main.go serve ${args}

run/cli/tidy:
	@go run -tags debug main.go tidy

run/server: config.json
	@rm -rf .esmd/log
	@if [ -d .esmd/storage ]; then find .esmd/storage -mindepth 1 -maxdepth 1 ! -name websites ! -name websites.db -exec rm -rf {} +; fi
	@go run -tags debug server/esmd/main.go --config=config.json

test/server:
	@./test/bootstrap.ts ${dir}

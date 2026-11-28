module github.com/qdxiao/pi-go/tests/chatagent

go 1.23.7

require (
	github.com/qdxiao/pi-go v1.0.0-rc.1
	github.com/qdxiao/pi-go/adapters/chatcompletions v1.0.0-rc.1
	github.com/qdxiao/pi-go/adapters/gormstore v1.0.0-rc.1
	github.com/qdxiao/pi-go/adapters/jsonschema v1.0.0-rc.1
	golang.org/x/net v0.33.0
)

require (
	filippo.io/edwards25519 v1.1.0 // indirect
	github.com/go-sql-driver/mysql v1.8.1 // indirect
	github.com/jackc/pgpassfile v1.0.0 // indirect
	github.com/jackc/pgservicefile v0.0.0-20240606120523-5a60cdf6a761 // indirect
	github.com/jackc/pgx/v5 v5.6.0 // indirect
	github.com/jackc/puddle/v2 v2.2.2 // indirect
	github.com/jinzhu/inflection v1.0.0 // indirect
	github.com/jinzhu/now v1.1.5 // indirect
	github.com/mattn/go-sqlite3 v1.14.22 // indirect
	github.com/santhosh-tekuri/jsonschema/v5 v5.3.1 // indirect
	golang.org/x/crypto v0.31.0 // indirect
	golang.org/x/sync v0.10.0 // indirect
	golang.org/x/text v0.21.0 // indirect
	gorm.io/driver/mysql v1.6.0 // indirect
	gorm.io/driver/postgres v1.6.0 // indirect
	gorm.io/driver/sqlite v1.6.0 // indirect
	gorm.io/gorm v1.31.2 // indirect
)

replace github.com/qdxiao/pi-go => ../..

replace github.com/qdxiao/pi-go/adapters/chatcompletions => ../../adapters/chatcompletions

replace github.com/qdxiao/pi-go/adapters/gormstore => ../../adapters/gormstore

replace github.com/qdxiao/pi-go/adapters/jsonschema => ../../adapters/jsonschema

package database

// ContentRepos groups repositories for the core content domain:
// movies, actresses, and their associated metadata (aliases, content IDs, tags).
// Callers that scrape or organize content accept this sub-struct
// rather than the full Repositories bag.
type ContentRepos struct {
	MovieRepo            MovieRepositoryInterface
	MovieProjectionRepo  MovieProjectionRepositoryInterface
	ActressRepo          ActressRepositoryInterface
	ActressAliasRepo     ActressAliasRepositoryInterface
	ContentIDMappingRepo ContentIDMappingRepositoryInterface
	MovieTagRepo         MovieTagRepositoryInterface
	MovieCreditRepo      MovieCreditRepositoryInterface
	CreditCollisionRepo  CreditCollisionRepositoryInterface
	DB                   *DB
}

// TranslationRepos groups repositories for translation lookups.
type TranslationRepos struct {
	GenreTranslationRepo   GenreTranslationRepositoryInterface
	ActressTranslationRepo ActressTranslationRepositoryInterface
}

// ReplacementRepos groups repositories for genre/word replacement rules.
// The genre handlers and aggregator both use these together.
type ReplacementRepos struct {
	GenreRepo            GenreRepositoryInterface
	GenreReplacementRepo GenreReplacementRepositoryInterface
	WordReplacementRepo  WordReplacementRepositoryInterface
}

// Repositories is the top-level repository bag. It embeds domain-oriented
// sub-structs consumed by downstream services alongside top-level lifecycle
// and system repositories.
type Repositories struct {
	ContentRepos
	TranslationRepos
	ReplacementRepos

	HistoryRepo     HistoryRepositoryInterface
	BatchFileOpRepo BatchFileOperationRepositoryInterface
	JobRepo         JobRepositoryInterface
	EventRepo       EventRepositoryInterface
	ApiTokenRepo    ApiTokenRepositoryInterface
	ProfileRepo     ProfileRepositoryInterface
}

// Repositories constructs and returns the full repository bag for the database.
func (db *DB) Repositories() Repositories {
	return Repositories{
		ContentRepos: ContentRepos{
			MovieRepo:            NewMovieRepository(db),
			MovieProjectionRepo:  NewMovieRepository(db),
			ActressRepo:          NewActressRepository(db),
			ActressAliasRepo:     NewActressAliasRepository(db),
			ContentIDMappingRepo: NewContentIDMappingRepository(db),
			MovieTagRepo:         NewMovieTagRepository(db),
			MovieCreditRepo:      NewMovieCreditRepository(db),
			CreditCollisionRepo:  NewCreditCollisionRepository(db),
			DB:                   db,
		},
		TranslationRepos: TranslationRepos{
			GenreTranslationRepo:   newGenreTranslationRepository(db),
			ActressTranslationRepo: newActressTranslationRepository(db),
		},
		ReplacementRepos: ReplacementRepos{
			GenreRepo:            newGenreRepository(db),
			GenreReplacementRepo: NewGenreReplacementRepository(db),
			WordReplacementRepo:  NewWordReplacementRepository(db),
		},
		HistoryRepo:     NewHistoryRepository(db),
		BatchFileOpRepo: NewBatchFileOperationRepository(db),
		JobRepo:         NewJobRepository(db),
		EventRepo:       NewEventRepository(db),
		ApiTokenRepo:    NewApiTokenRepository(db),
		ProfileRepo:     NewProfileRepository(db),
	}
}

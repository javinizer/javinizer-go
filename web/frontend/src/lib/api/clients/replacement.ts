import type {
	GenreReplacement,
	GenreReplacementListResponse,
	GenreReplacementCreateRequest,
	GenreReplacementUpdateRequest,
	IgnoredGenresResponse,
	FavoriteGenresResponse,
	GenreListUpdateRequest,
	GenreAddRequest,
	WordReplacement,
	WordReplacementListResponse,
	WordReplacementCreateRequest,
	WordReplacementUpdateRequest,
	ImportResponse,
	GenreReplacementsImportRequest,
	WordReplacementsImportRequest,
} from '../types';
import { BaseClient } from './common';

export class ReplacementClient extends BaseClient {
	listGenreReplacements(params?: {
		limit?: number;
		offset?: number;
	}): Promise<GenreReplacementListResponse> {
		return this.request(this.withQuery('/api/v1/genres/replacements', params));
	}
	createGenreReplacement(request: GenreReplacementCreateRequest): Promise<GenreReplacement> {
		return this.post('/api/v1/genres/replacements', request);
	}
	async deleteGenreReplacement(id: number): Promise<void> {
		await this.del(`/api/v1/genres/replacements?id=${id}`);
	}
	updateGenreReplacement(request: GenreReplacementUpdateRequest): Promise<GenreReplacement> {
		return this.put('/api/v1/genres/replacements', request);
	}
	exportGenreReplacements(): Promise<GenreReplacement[]> {
		return this.request('/api/v1/genres/replacements/export', { method: 'GET' });
	}
	importGenreReplacements(request: GenreReplacementsImportRequest): Promise<ImportResponse> {
		return this.post('/api/v1/genres/replacements/import', request);
	}

	listIgnoredGenres(): Promise<IgnoredGenresResponse> {
		return this.request('/api/v1/genres/ignored');
	}
	addIgnoredGenre(request: GenreAddRequest): Promise<IgnoredGenresResponse> {
		return this.post('/api/v1/genres/ignored', request);
	}
	replaceIgnoredGenres(request: GenreListUpdateRequest): Promise<IgnoredGenresResponse> {
		return this.put('/api/v1/genres/ignored', request);
	}
	deleteIgnoredGenre(genre: string): Promise<IgnoredGenresResponse> {
		return this.del(`/api/v1/genres/ignored?genre=${encodeURIComponent(genre)}`);
	}

	listFavoriteGenres(): Promise<FavoriteGenresResponse> {
		return this.request('/api/v1/genres/favorites');
	}
	addFavoriteGenre(request: GenreAddRequest): Promise<FavoriteGenresResponse> {
		return this.post('/api/v1/genres/favorites', request);
	}
	replaceFavoriteGenres(request: GenreListUpdateRequest): Promise<FavoriteGenresResponse> {
		return this.put('/api/v1/genres/favorites', request);
	}
	deleteFavoriteGenre(genre: string): Promise<FavoriteGenresResponse> {
		return this.del(`/api/v1/genres/favorites?genre=${encodeURIComponent(genre)}`);
	}

	listWordReplacements(params?: {
		limit?: number;
		offset?: number;
	}): Promise<WordReplacementListResponse> {
		return this.request(this.withQuery('/api/v1/words/replacements', params));
	}
	createWordReplacement(request: WordReplacementCreateRequest): Promise<WordReplacement> {
		return this.post('/api/v1/words/replacements', request);
	}
	updateWordReplacement(request: WordReplacementUpdateRequest): Promise<WordReplacement> {
		return this.put('/api/v1/words/replacements', request);
	}
	async deleteWordReplacement(id: number): Promise<void> {
		await this.del(`/api/v1/words/replacements?id=${id}`);
	}
	exportWordReplacements(): Promise<WordReplacement[]> {
		return this.request('/api/v1/words/replacements/export', { method: 'GET' });
	}
	importWordReplacements(request: WordReplacementsImportRequest): Promise<ImportResponse> {
		return this.post('/api/v1/words/replacements/import', request);
	}
}

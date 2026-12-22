import { defineReplacementCrudSuite } from '../helpers';

defineReplacementCrudSuite({
	suite: '/genres: real CRUD UI against the e2emock backend',
	route: '/genres',
	apiPath: '/api/v1/genres/replacements',
	heading: 'Genres',
	exactHeading: true,
	prefix: 'E2E-GENRE-',
	listPlaceholder: 'e.g., HD',
	addReplacementPlaceholder: 'e.g., High Definition',
	listReplacement: 'High Definition',
	scopeAddToCard: 'Add a new genre replacement rule',
});

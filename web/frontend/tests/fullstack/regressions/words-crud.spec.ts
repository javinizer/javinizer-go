import { defineReplacementCrudSuite } from '../helpers';

defineReplacementCrudSuite({
	suite: '/words: real CRUD UI against the e2emock backend',
	route: '/words',
	apiPath: '/api/v1/words/replacements',
	heading: 'Word Replacements',
	prefix: 'E2E-WORD-',
	listPlaceholder: 'e.g., R**e',
	addReplacementPlaceholder: 'e.g., Rape',
	listReplacement: 'Uncensored',
});

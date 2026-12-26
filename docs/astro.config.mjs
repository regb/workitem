import sitemap from '@astrojs/sitemap';
import starlight from '@astrojs/starlight';
import { defineConfig } from 'astro/config';

const repository = 'https://github.com/regb/workitem';

export default defineConfig({
  site: 'https://regb.github.io',
  base: process.env.NODE_ENV === 'development' ? '/' : '/workitem',
  devToolbar: { enabled: false },
  integrations: [
    starlight({
      title: 'wi',
      description: 'Work items for AI-assisted development: the issue, the change, the agent and the review in one record.',
      disable404Route: true,
      social: [{ icon: 'github', label: 'GitHub', href: repository }],
      editLink: { baseUrl: `${repository}/edit/main/docs/` },
      customCss: ['./src/styles/custom.css'],
      sidebar: [
        { label: 'Overview', slug: 'index' },
        {
          label: 'Getting started',
          items: [
            { label: 'Install wi', slug: 'getting-started/installation' },
            { label: 'Install with Nix', slug: 'guides/nix' },
            { label: 'Quick start', slug: 'getting-started/quick-start' },
          ],
        },
        {
          label: 'Core concepts',
          items: [
            { label: 'Work items', slug: 'concepts/work-items' },
            { label: 'Repositories', slug: 'concepts/repositories' },
            { label: 'Lifecycle', slug: 'concepts/lifecycle' },
            { label: 'Workspaces', slug: 'concepts/workspaces' },
            { label: 'Agents and conversations', slug: 'concepts/agents' },
            { label: 'Attention', slug: 'concepts/attention' },
            { label: 'Ownership and access', slug: 'concepts/access' },
            { label: 'Token usage and cost', slug: 'concepts/token-usage' },
          ],
        },
        {
          label: 'Guides',
          items: [
            { label: 'Everyday workflow', slug: 'guides/everyday-workflow' },
            { label: 'Delegate work', slug: 'guides/delegation' },
            { label: 'Review agent work', slug: 'guides/review-and-follow-up' },
            { label: 'Use tmux', slug: 'guides/tmux' },
            { label: 'Run agents on a remote machine', slug: 'guides/ssh' },
            { label: 'Run agents in Kubernetes', slug: 'guides/kubernetes' },
            { label: 'Write a slot driver', slug: 'guides/slot-driver' },
            { label: 'Merge completed work', slug: 'guides/merging' },
            { label: 'Write prompt templates', slug: 'guides/prompt-templates' },
            { label: 'Schedule recurring work', slug: 'guides/schedules' },
          ],
        },
        {
          label: 'Reference',
          items: [
            { label: 'Command map', slug: 'reference/commands' },
            { label: 'Configuration', slug: 'reference/configuration' },
            { label: 'Daemon API', slug: 'reference/api' },
            { label: 'Agent driver protocol', slug: 'reference/agent-driver-protocol' },
            { label: 'Data and diagnostics', slug: 'reference/data-and-diagnostics' },
            { label: 'Provider usage', slug: 'reference/provider-usage' },
            { label: 'Troubleshooting', slug: 'reference/troubleshooting' },
          ],
        },
        { label: 'Philosophy', slug: 'philosophy/philosophy' },
      ],
    }),
    sitemap(),
  ],
});

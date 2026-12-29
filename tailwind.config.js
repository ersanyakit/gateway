module.exports = {
  content: [
    './views/**/*.html'
  ],
  theme: {
    extend: {
      colors: {
        ink: 'var(--color-ink)',
        muted: 'var(--color-muted)',
        line: 'var(--color-line)',
        surface: '#ffffff',
        wash: 'var(--color-surface)',
        accent: 'var(--color-accent)',
        accentSoft: 'var(--color-accent-soft)',
        accentHover: 'var(--color-accent-pressed)'
      },
      boxShadow: {
        soft: '0 20px 52px rgba(19, 19, 19, 0.08)',
        glow: 'var(--shadow-action)'
      }
    }
  }
}

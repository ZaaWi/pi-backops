import { marked, type Token } from 'marked';
import { h, type ComponentChildren } from 'preact';

// Use only the lexer. No HTML, navigation or remote images from a completion.
function render(tokens: Token[] = []): ComponentChildren {
  return tokens.map((t) => {
    switch (t.type) {
      case 'space':
        return null;
      case 'heading':
        return h('h' + Math.min(t.depth + 1, 6), {}, render(t.tokens));
      case 'paragraph':
        return <p>{render(t.tokens)}</p>;
      case 'strong':
        return <strong>{render(t.tokens)}</strong>;
      case 'em':
        return <em>{render(t.tokens)}</em>;
      case 'del':
        return <del>{render(t.tokens)}</del>;
      case 'text':
        return t.tokens ? render(t.tokens) : t.text;
      case 'code':
        return (
          <pre>
            <code>{t.text}</code>
          </pre>
        );
      case 'codespan':
        return <code>{t.text}</code>;
      case 'br':
        return <br />;
      case 'hr':
        return <hr />;
      case 'blockquote':
        return <blockquote>{render(t.tokens)}</blockquote>;
      case 'list': {
        const items = t.items.map((item: { tokens: Token[] }) => <li>{render(item.tokens)}</li>);
        return t.ordered ? <ol start={Number(t.start) || 1}>{items}</ol> : <ul>{items}</ul>;
      }
      case 'link':
        return render(t.tokens);
      case 'image':
        return t.text;
      case 'table':
        return (
          <table>
            <thead>
              <tr>
                {t.header.map((c: { tokens: Token[] }) => (
                  <th>{render(c.tokens)}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {t.rows.map((row: { tokens: Token[] }[]) => (
                <tr>
                  {row.map((c) => (
                    <td>{render(c.tokens)}</td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        );
      default:
        return t.raw;
    }
  });
}
export function Markdown({ text }: { text: string }) {
  try {
    return (
      <article style={{ overflowWrap: 'anywhere', overflowX: 'auto' }}>
        {render(marked.lexer(text))}
      </article>
    );
  } catch {
    return <pre>{text}</pre>;
  }
}

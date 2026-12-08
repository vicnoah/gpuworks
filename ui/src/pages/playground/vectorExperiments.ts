export interface VectorDocument {
  id: number;
  text: string;
}

export interface Candidate {
  number: number;
  text: string;
}

export interface ScoredDocument extends Candidate {
  score: number;
}

export function candidatesFrom(documents: VectorDocument[]): Candidate[] {
  return documents.map(({ text }, index) => ({ number: index + 1, text: text.trim() })).filter(doc => doc.text);
}

function record(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}

// Associate vectors with the submitted inputs even when the engine returns them out of order.
export function unitVectors(raw: unknown, count: number): number[][] | undefined {
  if (!record(raw) || !Array.isArray(raw.data) || raw.data.length !== count) return;
  const ordered: number[][] = [];
  for (const row of raw.data) {
    if (!record(row)) return;
    const index = row.index === undefined && count === 1 ? 0 : row.index;
    if (typeof index !== "number" || !Number.isInteger(index) || index < 0 || index >= count || ordered[index]) return;
    const vector = row.embedding;
    if (!Array.isArray(vector) || !vector.length || !vector.every(v => typeof v === "number" && Number.isFinite(v))) return;
    const length = Math.sqrt(vector.reduce((sum, v) => sum + v * v, 0));
    if (!length || !Number.isFinite(length)) return;
    ordered[index] = vector.map(v => v / length);
  }
  return ordered;
}

const embeddingBatchSize = 32;

export async function semanticScores(
  documents: Candidate[], query: string, cache: Map<string, number[]>,
  embed: (texts: string[]) => Promise<unknown>, invalidResponse: string,
): Promise<ScoredDocument[]> {
  const texts = new Set(documents.map(doc => doc.text));
  const missing = [...texts].filter(text => !cache.has(text));
  for (let start = 0; start < missing.length; start += embeddingBatchSize) {
    const batch = missing.slice(start, start + embeddingBatchSize);
    const vectors = unitVectors(await embed(batch), batch.length);
    if (!vectors) throw new Error(invalidResponse);
    batch.forEach((text, index) => cache.set(text, vectors[index]));
  }
  for (const text of cache.keys()) if (!texts.has(text)) cache.delete(text);
  const queryVector = unitVectors(await embed([query]), 1)?.[0];
  if (!queryVector) throw new Error(invalidResponse);
  return documents.map(doc => {
    const vector = cache.get(doc.text);
    if (!vector || vector.length !== queryVector.length) {
      cache.clear();
      throw new Error(invalidResponse);
    }
    // Both vectors have unit length, so their dot product is the cosine similarity.
    const cosine = vector.reduce((sum, v, i) => sum + v * queryVector[i], 0);
    return { ...doc, score: Math.max(-1, Math.min(1, cosine)) };
  }).sort((a, b) => b.score - a.score || a.number - b.number);
}

export function rerankScores(raw: unknown, documents: Candidate[]): ScoredDocument[] | undefined {
  const rows = Array.isArray(raw) ? raw : record(raw) ? raw.results : undefined;
  if (!Array.isArray(rows)) return;
  const scoreField = Array.isArray(raw) ? "score" : "relevance_score";
  const scores: ScoredDocument[] = [];
  const seen = new Set<number>();
  for (const row of rows) {
    if (!record(row)) return;
    const { index } = row;
    const score = row[scoreField];
    if (typeof index !== "number" || !Number.isInteger(index) || !documents[index] || seen.has(index)) return;
    if (typeof score !== "number" || !Number.isFinite(score)) return;
    seen.add(index);
    scores.push({ ...documents[index], score });
  }
  return scores.sort((a, b) => b.score - a.score || a.number - b.number);
}

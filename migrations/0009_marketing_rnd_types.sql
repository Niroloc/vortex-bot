-- Разовые крупные траты отдельными строками ОПиУ, ниже операционной прибыли: маркетинг и R&D.
-- Значения enum нельзя использовать в той же транзакции, где они добавлены, — поэтому отдельная миграция.
ALTER TYPE cash_activity ADD VALUE IF NOT EXISTS 'marketing';
ALTER TYPE cash_activity ADD VALUE IF NOT EXISTS 'rnd';
